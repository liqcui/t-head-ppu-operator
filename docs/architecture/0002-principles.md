# 0002 — 设计原理

> 这一篇解释「为什么这么设计」，而不是「设计成什么样」。0001 讲结构，0003 讲模块。

## 1. 声明式收敛，而不是安装脚本

一个离线集群装 PPU 支持，用脚本也能做：`kubectl apply` 五个 YAML，`kubectl label` 打标签，`kubectl wait`。问题不在第一次，在第二次：

- 有人手工 `kubectl edit ds` 调了镜像，三个月后无人知道当前版本从哪来；
- kubelet 升级后 socket 路径变了，插件静默失效；
- 换了机型（M890P → 810E），MIG 能力变了，标签没变。

Operator 的价值不是「帮你 apply」，而是**持续把实际状态拉回声明状态**，并且**把偏差说出来**。所以本工程所有组件都满足三条：

1. 幂等：重复 Apply 不产生变更（server-side apply + 固定 fieldManager）；
2. 可观测：有 observed state，有 reason；
3. 可清除：`disabled` 后不留残渣（Cleanup 幂等）。

## 2. 组件状态机而非一次性渲染

NVIDIA GPU Operator 用 Helm chart 表达每个组件，由 operator 按序 `helm install/upgrade`。ROCm operator 类似但更轻。本工程用**代码内嵌 manifest 模板 + server-side apply**，不用 Helm，理由：

| 维度 | Helm | 内嵌模板 + SSA |
|---|---|---|
| 依赖 | 需要 helm 库或二进制 | 仅 k8s 客户端 |
| 可调试性 | `helm get manifest` 之外难以插入逻辑 | 模板即代码，可单测渲染结果 |
| 三方 chart 复用 | 强 | 弱（NFD 这类仍建议用上游 chart） |
| 离线可控 | 需要 chart 仓库 | 全在二进制里 |

结论：**自己的组件用内嵌模板；NFD 这种上游组件用官方 chart 的等价清单**（我们不引入 Helm 依赖，直接内嵌 NFD 的最小清单，并在文档里标注上游版本）。

这不是「重复造 Helm」。是本工程只需要一个能力：把一组对象确定性地 apply 出去。Helm 的 release 管理、hook、values 合并都是额外复杂度。

## 3. driver 组件是校验器，不是安装器

这是本工程与 NVIDIA/ROCm 最大的原理差异，必须讲清。

NVIDIA/ROCm 的 Operator 会**装驱动**：容器化驱动 DaemonSet 在宿主机上编译/加载内核模块。它们这么做的前提是：用户从 NGC/ROCm 官方拿驱动，版本由 Operator 统一管理，节点是「干净」的。

平头哥的离线场景前提不同：

- 驱动 + firmware + SDK 由**装机镜像**统一提供（CubeStack 的 `t_head_ppu_runtime` 模块）；
- 现场是内网，驱动包通过离线介质分发，版本与 kernel 强绑定（`alipci`/`alixpu`/`alixpu_peermem` 三个模块必须同版本）；
- 一旦 Operator 也能装驱动，就出现了**两个驱动所有者**，这是最坏的情况：版本漂移时无法判断谁覆盖了谁。

所以 `driver` 组件的默认职责是**验证并声明**：

```
校验项（任一失败 → gpu.ready=false，devicePlugin 不启动）：
  1. /sys/module/alixpu 存在
  2. 三模块齐全：alipci, alixpu, alixpu_peermem
  3. /sys/module/alixpu/version 可读且 >= spec.driver.minVersion
  4. /dev/alixpu 与 /dev/alixpu_ctl 均存在（共享控制节点，缺一卡不可用）
  5. /proc/driver/alixpu/ppus/ 至少有一个条目
  6. ppu-smi 可执行（仅当 spec.metrics.enabled 或 topology 需要时必需）
```

`mode: managed` 保留但默认 `disabled`，并且文档明确写：**只有在没有装机镜像管理的场景才打开**。开关存在是为了架构完整性，不是为了默认路径。

代价：Operator 无法自愈「驱动崩了」。这是有意的——驱动崩溃需要重新加载内核模块，那是装机/运维层面的动作，不是 Operator 该做的。Operator 能做的是**快速、准确地报告**，把 MTTR 从「查日志两小时」降到「看 reason 一分钟」。

## 4. 设备发现：`/dev` 是唯一事实源，`ppu-smi` 是增强

原插件的核心判断：设备节点存在 = KMD 已初始化该卡；`ppu-smi` 属于 SDK，装在业务镜像侧，用它做健康判定会误判（容器内缺库是常态）。

本工程继承这个判断，但补了两个原插件没有的能力：

**a) Rdev 校验。** `/dev/alixpu_ppu<N>` 的 `N` 与驱动内部的 device minor **不保证相等**（GPUStack 观测到 `minor-1`，GPUWorks 遇到 vfio 重编号）。所以发现流程是：

```
枚举候选：index → driver minor → driver minor-1 → ppu-smi minor → ppu-smi minor-1
对每个候选 stat(2) 取 Rdev，与 /proc/driver/alixpu/ppus/*/information 的 "Device Minor" 比对
只有 Rdev 一致的候选才算可信设备
```

这一步是防止「把 A 卡分配给了 B 容器」的唯一可靠手段。宁可少报，不可错报。

**b) 双源交叉验证。** sysfs PCI 扫描（vendor `0x1ded` + class `0x0302`）给出「物理上插了几张卡」；`/proc` + `/dev` 给出「驱动认了几张卡」。两者不一致时：

- sysfs 多、驱动少 → 部分卡 KMD 初始化失败，`gpu.ready=false`，reason 写明差额；
- 驱动多、sysfs 少 → 几乎不可能，若出现则说明 PCI class 白名单/枚举异常，只告警不阻断。

**不采信 `ppu-smi` 的原因**：它的输出格式随 SDK 版本变化，且依赖 `LD_LIBRARY_PATH`。Agent 镜像如果要跑 `ppu-smi`，就必须挂载宿主 `/usr/local/PPU_SDK`——这会破坏 scratch 镜像的干净性。所以设计成**默认不依赖**：`--sdk-path` 显式给了才用。

## 5. 一个二进制，多个子系统

原仓库是三个二进制（plugin / exporter / labeler 模式）。Operator 把它们合并成一个 `agent`，用 `--mode` 选择子系统，理由：

1. **同一份发现结果复用**：device plugin、labeler、metrics 都要「数卡」，三份独立实现必然漂移。合并后用一次 `inventory` 快照，三者一致。
2. **一张 DaemonSet 而非三张**：离线集群里少一张 DS = 少一次镜像分发、少一份 RBAC、少一个排障入口。
3. **启动顺序可控**：`preflight 失败 → 不注册设备插件` 这个顺序在进程内是强制的；分成三个 Pod 就只能靠标签和 nodeSelector 弱保证。

代价：一个子系统 panic 会带走全部。所以每个子系统单独 `recover()` 并上报，见 `internal/agent/agent.go`。

`--mode` 列表：

| mode | 子系统 | 说明 |
|---|---|---|
| `device-plugin` | 发现 + 注册 + 分配 | 仅 PPU 节点 |
| `labeler` | 发现 + 标签 | 全节点（含 `installed=false`） |
| `exporter` | 发现 + `/metrics` | 仅 PPU 节点 |
| `topology` | 发现 + 注解 | 仅 PPU 节点 |
| `validator` | 全链路探测，退出码表达结果 | Job |
| `all` | 上述除 validator | 小集群省资源（默认部署形态） |

## 6. 健康判定：分级，不二值

一张卡的状态不是「好/坏」，而是：

```
Healthy     Rdev 校验通过，无严重告警
Degraded    Rdev 通过，但有可恢复告警（ECC 可纠正计数偏高、温度高）
Unhealthy   Rdev 失败，或 Xid reset/reboot/power-cycle 计数增长，或 remapped-row failure
Unknown     无法读取（/proc 不可读、smi 不可用）—— 不参与分配
```

`Unknown` 不当作 `Healthy`。这是安全默认：读不到 = 不可信 = 不分配。设备插件只上报 `Healthy` 与 `Degraded`，`Unhealthy/Unknown` 从 `allocatable` 中剔除（通过 `ListAndWatch` 推送新列表实现，无需重启）。

## 7. 为什么不用 Prometheus 客户端库

`metrics` 组件的输出是 DCGM exporter 兼容的文本格式（`DCGM_FI_DEV_FB_USED` 等），目的是**复用现成 Grafana 面板**。引入 `client_golang` 只为生成几行文本不值当，且会显著增大 scratch 镜像（>15MB vs 2MB）。用 60 行 `fmt.Fprintf` 写出符合 exposition format 的文本即可，`ppu_exporter_up` 表达抓取成功与否。

代价：没有 histogram/summary 原生支持，没有内置并发安全。前者不需要（GPU 指标都是 gauge），后者用一个 `sync.Mutex` 保护快照即可。

## 8. 失败模式与兜底矩阵

| 失败 | 检测者 | 兜底 |
|---|---|---|
| Manager 挂了 | Deployment 重启 | 节点面不受影响（附录：Operator 不在关键路径上） |
| Agent 挂了 | DaemonSet 重启 | 设备资源短时归零；`restartPolicy: Always` |
| kubelet 重启 | 插件 socket 监视 | 3s 内重注册 |
| 设备热插拔 | 5s 周期重扫 | `ListAndWatch` 增量推送 |
| 节点 NotReady | 调度器 | labeler 写 `installed=false`（60s 内） |
| 策略写错 | CRD validation + webhook | `state` 枚举校验，非法值直接拒绝 |

**关键性质：控制面不在数据面关键路径上。** Manager 挂掉后，已注册的设备插件继续工作，Pod 继续被分配卡。这是本设计能接受「Manager 单副本、无 leader election 也行」的原因（实际仍建议 2 副本 + leader election，见 deploy/manager）。
