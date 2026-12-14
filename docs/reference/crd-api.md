# PPUClusterPolicy API 参考

字段取证自 `api/v1alpha1/ppuclusterpolicy_types.go` 与 `internal/component/**`
（v0.1.9）。文中的「默认值」不是 CRD 的 `default:` 注解，而是控制器渲染时填充
的，所以 `kubectl get ppucp cluster -o yaml` **看不到**它们。这是刻意的：默认值
写进 CRD 就成了不可回退的 schema 契约。

节点契约（标签、注解、condition、Pod 内环境变量）见
[`node-contract.md`](node-contract.md)；状态词表见
[`status-vocabulary.md`](status-vocabulary.md)。

---

## 1. 对象身份

| 项 | 值 |
|---|---|
| Kind | `PPUClusterPolicy`（`ppu.alibabacloud.com/v1alpha1`） |
| 作用域 | **Cluster**（集群级） |
| 对象名 | 必须是 `cluster`，全集群只允许一个 |
| 短名 | `ppucp` |
| Finalizer | `ppu.alibabacloud.com/finalizer` |
| 子资源 | `status` |

**单例约束怎么执行的**：控制器对 `metadata.name != "cluster"` 的对象发一条
`InvalidPolicyName` Warning 事件后直接返回，既不报错也不收敛。误建的
`ppucp default` 会安静地躺着，`status` 永远是空的。看到空 status 时，第一件事
是确认对象名。

**删除语义**：`kubectl delete ppucp cluster` 触发 finalizer，控制器按组件顺序
`Render → Cleanup` 逐个删除它拥有的对象，全部成功后才摘掉 finalizer。删除卡在
`Terminating` 说明某个组件清理持续失败——看 manager 日志，不要强删 finalizer。

> **改 `spec.namespace` 等于重装。** 对象按新 namespace 重新渲染，旧 namespace
> 里的 DaemonSet/Job 不会被自动清理（清理是按新名字找对象的）。要换
> namespace，先删 policy 等对象清空，再改字段重建。

---

## 2. 镜像解析优先级

每个组件都接受 `image` + `version`，解析在 `internal/component/helpers.go:ResolveImage`：

| `image` | `version` | 实际使用 |
|---|---|---|
| 空 | 空 | 组件内置默认镜像 |
| 空 | 有 | 默认镜像换 tag，registry 路径不变 |
| 有 | 空 | 给定的 `image` 原样使用 |
| 有 | 有 | `image` 去掉自带 tag，再接 `:version` |

`stripTag` 用「最后一个 `:` 是否在最后一个 `/` 之后」判断，所以
`registry:5000/img:tag` 会正确拆成 `registry:5000/img` + `tag`，不会把 registry
端口误当 tag 切掉。

拆成两个字段的理由：离线环境换 tag 的频率远高于换 registry，只改 `version`
就不必重复整个路径，也就不会因为复制路径漏字符拉错镜像。

---

## 3. `ComponentSpec`（八个组件共有的五个字段）

| 字段 | 类型 | 默认 | 语义 |
|---|---|---|---|
| `state` | `enabled` / `disabled` / `ignored` | `enabled` | 见 §3.1，最容易误用的字段 |
| `image` | string | 组件默认 | 见 §2 |
| `version` | string | 组件默认 | 见 §2 |
| `args` | []string | `[]` | **追加**到组件默认参数之后，不是替换；Operator 自己的 flag 始终生效 |
| `env` | map[string]string | `{}` | 注入容器环境变量。**当前版本未接线，见 §9** |

### 3.1 `state` 三态

| 值 | Render | apply | 删除已有对象 | 对下游 |
|---|---|---|---|---|
| `enabled` | 是 | 是 | — | 按 Ready 判断 |
| `disabled` | **是**（为了知道删什么） | 否 | **是** | 视为通过，不阻塞 |
| `ignored` | 否 | 否 | 否 | 视为通过，不阻塞 |

只有 `disabled` 与 `ignored` 的差别是承重的：

- 想「关掉这个组件」→ `disabled`，Operator 负责删干净。
- 想「这个组件由别的系统管」→ `ignored`，Operator 一根手指都不碰。

用反的后果：拿 `ignored` 当「关闭」用，会留下没人管的 DaemonSet 继续上报容量；
拿 `disabled` 当「别人管」用，会删掉别人的工作负载。

`disabled` 仍然要求 `Render` 成功——渲染不出来就不知道删什么，此时报
`Error/RenderFailed`，而不是假装清理成功。

---

## 4. `spec.common`：集群级公共字段

`common` 合并进每一个 DaemonSet 和 Job 的 pod template，单组件字段仍然优先。

| 字段 | 合并语义 | 冲突时谁赢 |
|---|---|---|
| `nodeSelector` | map 合并 | **组件自身的键赢** |
| `tolerations` | 仅当组件自身为空时整体采用 | 组件自身 |
| `resources` | 应用到 agent 容器 | `common`（无 per-component 覆盖） |
| `imagePullSecrets` | 追加 | 合并 |
| `priorityClassName` | 覆盖组件默认 | `common` |
| `hostNetwork` | 覆盖 | `common` |
| `privileged` | 覆盖 | `common` |
| `labels` / `annotations` | 合并进 pod template | 同名键以 `common` 为准 |

`nodeSelector` 与 `tolerations` 的语义**故意不一致**：前者按键合并（组件加硬件
存在性，用户加节点池，两者都要生效），后者是整体替换（容忍度是成套策略，半合并
会产生谁都想不到的组合）。

`devicePlugin` 组件自身始终设 `privileged: true`（部分发行版的 device cgroup 会
拒绝非特权容器访问 `/dev/alixpu-caps`），`common.privileged: true` 会把其余组件
也放开。

---

## 5. 逐组件字段

### 5.1 `nodeFeature`

| 字段 | 默认 | 说明 |
|---|---|---|
| `reuseExisting` | `false` | `true` 时**不创建任何对象**，改为消费集群已有的 `NodeFeatureRule/thead-ppu-presence`（CubeStack 装机自带）及其 `thead.com/ppu.present` 标签 |
| `deviceClassWhitelist` | `[]` | 预留字段，当前渲染路径未使用 |

只渲染一个 `NodeFeatureRule/ppu-detection`，**不创建 NFD worker 的 ConfigMap**：
NFD worker 配置在 NFD 自己的 namespace，跨 namespace 的 ConfigMap 挂不进去，
写了也没人读。参考集群的 NFD 默认配置已能报 `pci-0302_1ded.present`。

### 5.2 `driver`

| 字段 | 默认 | 说明 |
|---|---|---|
| `mode` | 空 = `host` 行为 | `host` / `managed` / `auto` |
| `minVersion` | 空 = 不校验 | 与 `/sys/module/alixpu/version` 比较，低于则 `DriverVersionTooOld` |
| `managedImage` | `harbor.isuanova.com/t-head/ppu/busybox:1.36` | 特权安装器镜像 |
| `installCommand` | `["/bin/sh","-c",<内置脚本>]` | 安装器入口 |
| `installArgs` | `[]` | 传给 `installCommand`；命令为空时作为脚本 |

| `mode` | 渲染 `ppu-driver-installer` | 行为 |
|---|---|---|
| `host`（含空值） | 否 | 只校验，绝不 load/unload/upgrade |
| `managed` | 是 | 用特权容器装 KMD |
| `auto` | 是 | 仅当 `/sys/module/alixpu` 不存在时才装；已有驱动直接复用 |

`ppu-driver-check` watchdog **在任何模式下都会创建**：它写 `gpu.ready` 标签和
`PPUReady` 节点条件，是下游所有组件的门控来源。

### 5.3 `devicePlugin`

| 字段 | 默认 | 说明 |
|---|---|---|
| `resourceName` | `alibabacloud.com/ppu` | 上报的扩展资源名，改它会打断存量清单 |
| `allocateEnv` | `[]` | `Allocate` 时注入的环境变量，`{INDICES}` / `{UUIDS}` 由插件展开，可重复 |
| `sdkPath` | 空 | 挂载宿主机 SDK 供 `ppu-smi` 增强；空 = 只用设备节点，推荐默认 |
| `sdkLibPath` | 空 = 由 `sdkPath` 推导 | 前置到 `LD_LIBRARY_PATH` |

`allocateEnv` 是唯一能解决「容器里看到全部 8 张卡」的旋钮。NVIDIA 在 `Allocate`
里硬编码 `NVIDIA_VISIBLE_DEVICES`，本 Operator 把它变成可配，因为 PPU SDK 认的
变量名由厂商定义：

```yaml
devicePlugin:
  allocateEnv:
    - PPU_VISIBLE_DEVICES={INDICES}
```

### 5.4 `labeler`

| 字段 | 默认 | 说明 |
|---|---|---|
| `labelPrefix` | `ppu.alibabacloud.com/` | 自动补结尾 `/`，有无斜杠等价 |
| `factsPath` | `/etc/ppu/node-facts.json` | 装机脚本产出的静态事实文件，缺失不是错误 |

labeler 只调度到带 PPU 标签的节点（`PPUNodeAffinity`，见 §8），因此非 PPU 节点
没有 `gpu.installed` 标签。`gpu.installed=false` 只出现在「有卡但驱动不可用」的
节点上，用来区分「有卡但坏了」和「没卡」。

### 5.5 `topology`

无独有字段。**不创建任何对象**：拓扑报告跑在 agent 进程内，写节点注解
`ppu.alibabacloud.com/topology`。这个组件的存在只为让「注解写成功了没」能在
`status.components` 里查到，不必翻日志。

### 5.6 `metrics`（内置轻量 exporter）

| 字段 | 默认 | 说明 |
|---|---|---|
| `port` | `9402` | Service `ppu-metrics` 与 agent `--metrics-addr` 同值 |
| `config` | 空 = 暴露全部 family | 宿主机 CSV 白名单，首列是 family，`#` 开头为注释 |

只拥有 Service，没有 DaemonSet——exporter 跑在 `ppu-agent` 进程里。

### 5.7 `exporter`（官方 DCGM 兼容 exporter）

| 字段 | 默认 | 说明 |
|---|---|---|
| `port` | `9400` | 与官方 `ppu-exporter` 对齐 |
| `metricsConfig` | 镜像默认（`/etc/dcgm-exporter/ack-used-dcp-metrics.csv`） | 指标 CSV 路径 |
| `podResources` | `false` | 挂载 `/var/lib/kubelet/pod-resources` 以获得 pod/namespace 标签 |
| `runtimeSocket` | `/run/containerd/containerd.sock` | `podResources` 为 true 时挂的 socket；设为 `-` 跳过 |

与内置 exporter 同时存在不冲突但**会重复**：两边都暴露 `DCGM_FI_DEV_*`，
Prometheus 会为 8 张卡存 16 条序列。抓取时按 `job` 过滤，或只启用一个。

### 5.8 `validator`

| 字段 | 默认 | 说明 |
|---|---|---|
| `testImage` | `harbor.isuanova.com/t-head/ppu/busybox:1.36` | 验收 Pod 的镜像 |

Job 名带 spec 哈希（`ppu-validator-<hash>`），因为 pod template 不可变：改了
镜像或参数必须换名字，否则永远卡在 `field is immutable`。
`activeDeadlineSeconds: 300`、`ttlSecondsAfterFinished: 3600`、`backoffLimit: 1`。

验收脚本用 `test -c` 而不是 `ls`：名字对但类型是普通文件的路径能通过 `ls`，
却会在第一次 ioctl 失败。

---

## 6. `status`

| 字段 | 说明 |
|---|---|
| `phase` | `Pending` / `NotReady` / `Ready` / `Error` |
| `components[]` | 按**收敛顺序**排列，从上往下读就是「哪个先坏的」 |
| `components[].state` | `Ready`/`NotReady`/`Blocked`/`Disabled`/`Ignored`/`Error` |
| `components[].reason` | 封闭词表，见 [`status-vocabulary.md`](status-vocabulary.md) |
| `components[].ready` / `desired` | DaemonSet 用副本数，Job 用成功/失败数 |
| `conditions[]` | 聚合条件 `Ready`（仅当 `phase=Ready` 时为 `True`） |
| `nodes` | 从节点标签汇总的 `total` / `installed` / `ready` / `devices` |
| `observedGeneration` | 已收敛到的 spec 代数 |
| `lastReconcileTime` | 只在状态真变化时更新（`UpdatedAt` 同理） |

```
NAME      PHASE   NODES   DEVICES   AGE
cluster   Ready   1       8         3d
```

`NODES` 取 `status.nodes.installed`，`DEVICES` 取 `status.nodes.devices`
（所有 PPU 节点 `gpu.count` 之和）。

`nodes` 是**读标签**得到的，不是独立探测。manager 不重新数卡——两处各自数卡
必然会在热插拔后给出不一致的数字，最终没人相信任何一个。所以 `nodes` 的准确性
依赖 labeler 在工作；labeler 停了，这里就冻在最后一个值上。

---

## 7. 附录：每个组件实际渲染的 Kubernetes 对象

排查时靠这张表定位「该有的对象在不在」。

| 组件 | 对象 | 名字 | 备注 |
|---|---|---|---|
| `nodeFeature` | NodeFeatureRule | `ppu-detection` | `reuseExisting=true` 时不创建，改为期望 `thead-ppu-presence` |
| `driver` | DaemonSet | `ppu-driver-check` | 任何模式都创建，写 `gpu.ready` |
| | DaemonSet | `ppu-driver-installer` | 仅 `mode=managed` 或 `auto` |
| `devicePlugin` | DaemonSet | `ppu-agent` | `--mode=all`，含 device plugin + 内置 exporter + topology |
| `labeler` | DaemonSet | `ppu-node-labeler` | `--mode=labeler` |
| `topology` | 无 | — | 写节点注解 |
| `metrics` | Service | `ppu-metrics` | 端口 9402，selector `app=ppu-agent` |
| `exporter` | DaemonSet | `ppu-exporter` | 官方镜像 |
| | Service | `ppu-exporter` | 端口 9400 |
| `validator` | Job | `ppu-validator-<hash>` | TTL 1h |

**`ppu-agent` 这个名字容易误读**：它同时是 device plugin、内置 metrics exporter
和拓扑上报器。`--mode=all` 只组合这三个子系统，**不包含** labeler、driver、
validator（三者各有独立 DaemonSet / Job）。所以「ppu-agent 起来了」只证明了
device plugin 在跑，不证明标签或驱动就绪。

---

## 8. 附录：节点亲和性的四键兼容矩阵

`PPUNodeAffinity` 生成一个 OR 语义的 nodeAffinity，四个键**任一**为 `true` 即
匹配：

| 键 | 写入者 |
|---|---|
| `<labelPrefix>device` | 本 Operator 的 `NodeFeatureRule/ppu-detection` |
| `thead.com/ppu.present` | CubeStack 装机的 `thead-ppu-presence` 规则 |
| `feature.node.kubernetes.io/pci-0302_1ded.present` | NFD（class `0302`） |
| `feature.node.kubernetes.io/pci-1ded.present` | NFD（厂商级，任何 class） |

为什么要四个：同一个集群在不同装机代次里可能只有其中一两个键。只认一个键，
升级到新版 Operator 或换 NFD 版本时 DaemonSet 会整批消失，而且现象是
「Pod 数量 0，没有任何报错」。

`devicePlugin` 与 `validator` 不直接用这张矩阵，而是门控在
`<labelPrefix>gpu.ready=true`（由 driver watchdog 写入），这样「驱动校验没过」
的节点不会被设备插件占用。若 `driver.state != enabled`，`devicePlugin` 退回使用
四键矩阵，让预先验证过的宿主机仍能服务。

---

## 9. 已知与实现不一致之处（v0.1.9）

记录下来而不是悄悄绕过，因为跨版本升级时会踩到。

| 项 | 现状 | 影响 | 修法 |
|---|---|---|---|
| `spec.<组件>.env` | CRD 声明、渲染器（`DaemonSetOpts.Env`）支持，但**没有组件把它从 spec 传下去** | 写了 `env` 静默无效，容器里看不到这些变量 | 每个组件的 `Render` 里补一行 `Env: p.Spec.X.Env` |
| `LabelerSpec` 的 Go 注释 | 曾写「runs on every node, including nodes without PPU」 | 与实现（`PPUNodeAffinity`，只跑 PPU 节点）矛盾，会误导改代码的人 | 已改为「只跑 PPU 节点」 |
| `NFDNotInstalled` | `nfd.go:115` 用的是字符串字面量，不在 `Reason*` 常量表里 | 声明「closed vocabulary」但漏了一个，按常量枚举做告警会漏 | 补 `ReasonNFDNotInstalled` 常量 |
| `NotFound`（nfd） | 同上，`nfd.go:126` 字面量 | 与 `ReasonNotFound` 常量重复 | 改用常量 |
| `StatusFailed` | `components.go:129` 字面量 | 同上 | 改用常量 |
| `agent --mode=validator` | 存在且可用，但 CRD 的 validator 组件用的是 busybox + shell 脚本 | `ModeValidator` 目前只服务手动/`ppu-doctor` 场景 | 无（保留即可，但别以为 Job 跑的是 agent） |
| README 的组件表 | `nodeFeature` 写成「ConfigMap + NodeFeatureRule」 | 实际不创建 ConfigMap | 已在 README 修正 |
