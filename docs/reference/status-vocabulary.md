# 状态词表（Phase / State / Reason / Condition）

`api/v1alpha1` 里对 Reason 的注释写着「封闭词表，告警和看板按 Reason 匹配」。
这份文档就是那张表——在此之前它只存在于 Go 常量里。

**先记住一件事：这里有四套词，不能混用。**

| 层 | 载体 | 词表 | 谁产出 |
|---|---|---|---|
| 聚合结论 | `status.phase` | `Pending` / `NotReady` / `Ready` / `Error` | 控制器 `aggregate()` |
| 组件结论 | `status.components[].state` | 6 个 State | 各组件 `Status()` + 控制器 |
| 组件原因 | `status.components[].reason` | 本文件 §3 | 组件 / 控制器 |
| 节点结论 | Node `condition` | `PPUReady` / `DriverReady` / `DriverMissing` | agent 进程 |

节点条件用的是**另一套**短词（`PPUReady`、`DriverReady`、`DriverMissing`），
和 `components[].reason` 不是同一个命名空间。写告警时对错层是很常见的错误。

---

## 1. `status.phase` 的聚合规则

优先级 **Error > NotReady > Ready**，另有 `Pending` 表示尚未观测。

| Phase | 触发条件 | 含义 |
|---|---|---|
| `Pending` | 还没有任何组件状态 | 刚创建，或对象名不是 `cluster`（永远不会收敛） |
| `Error` | 任一组件 `state=Error` | 有东西坏了，需要人处理 |
| `NotReady` | 无 Error，但存在 `NotReady` / `Blocked` | 正在收敛，或卡在依赖上 |
| `Ready` | 所有组件处于 `Ready` / `Disabled` / `Ignored` | 全部就绪 |

关键点：**`Disabled` 和 `Ignored` 都算「通过」**。所以一个把 8 个组件全设为
`disabled` 的策略，`phase` 会是 `Ready`——这符合语义（期望即现状），但容易
让人误以为集群有卡。判断「真的有卡」要看 `status.nodes.devices`，不是看 phase。

同一优先级下有多个组件不合格时，`conditions[Ready].message` 只报**第一个**
（按收敛顺序），也就是最上游的那个。这是刻意的：修最上游的，下游会自动跟上。

---

## 2. `status.components[].state`

| State | 含义 | 是否阻塞下游 |
|---|---|---|
| `Ready` | 组件期望的对象存在且副本就绪 | 否 |
| `NotReady` | 对象已创建但未就绪（rollout 未完成、Pod 未 Running、Job 未完成） | **是** |
| `Blocked` | 自身没坏，但上游未就绪，因此未执行 apply | **是** |
| `Disabled` | 用户显式关闭，对象已删除 | 否 |
| `Ignored` | 用户声明不管，Operator 未触碰 | 否 |
| `Error` | 渲染、apply、清理或状态观测失败 | **是**（且直接把 phase 抬成 Error） |

`NotReady` 与 `Blocked` 的区别是排查的起点：`Blocked` 说明问题在**上游**，
`NotReady` 说明问题在**自己**。看 `reason` 就能区分。

---

## 3. Reason 全表

「产出点」列写的是代码位置；标 **字面量** 的表示它没走 `v1alpha1.Reason*`
常量——这是个已知缺陷，见 §6。

### 3.1 依赖与编排

| Reason | 产出组件 | 含义 | 处置 |
|---|---|---|---|
| `None` | 任意（Ready 时） | 无异常 | — |
| `DependencyNotReady` | 任意（Blocked） | 上游不是 Ready/Disabled/Ignored；message 里带上游状态 | 先修 message 里点名的那个组件 |
| `RenderFailed` | 任意 | 渲染 manifest 失败（模板/参数错误） | 看 message，通常是非法值 |
| `ApplyFailed` | 任意 | apply 或 cleanup 失败（RBAC、webhook、冲突） | 看 message 里的 API 错误 |
| `StatusFailed` **字面量** | 任意 | 观测状态时 API 调用失败 | 多半是 RBAC 或 apiserver 抖动 |
| `ComponentError` | phase 聚合 | 有组件 Error，用于 condition | 看 `components[]` 找第一个 Error |
| `ComponentNotReady` | phase 聚合 | 有组件未就绪，用于 condition | 同上 |

### 3.2 驱动与硬件

| Reason | 产出组件 | 含义 | 处置 |
|---|---|---|---|
| `DriverMissing` **字面量** | 节点 condition（agent） | 内核模块缺失或 preflight 失败 | `lsmod \| grep alixpu`；`dmesg \| grep alixpu` |
| `DriverReady` **字面量** | 节点 condition（agent） | 驱动校验通过（`gpu.ready=true`） | — |
| `PPUReady` **字面量** | 节点 condition（agent） | 设备插件已注册且 preflight 通过 | — |
| `DriverInstallerNotReady` | driver | `mode=managed/auto` 下安装器 DaemonSet 未就绪 | 看 installer Pod 日志与 `managedImage` |
| `DriverVersionTooOld` | driver | **当前不会产出**（见 §6）：版本过低会报成 `DriverMissing` | 读 message 判断 |
| `NoPPUNode` | 任意 DaemonSet 组件 | 没有节点匹配亲和性（desired=0） | 查 §8 的四键矩阵是否都没打上 |

**preflight 失败的细节只写在 message 里**，reason 一律是 `DriverMissing`：
缺模块、版本过低、共享节点缺失三种情况都收敛到这一个词上。想区分必须读
message 或直接在节点上跑校验。

### 3.3 资源归属

| Reason | 产出组件 | 含义 | 处置 |
|---|---|---|---|
| `DuplicateResource` | devicePlugin | 检测到别的控制器也在上报同名资源（旧 `thead-ppu/ppu-device-plugin`） | 用 nodeSelector 停掉旧 DS，见 deployment.md §3。Operator **不会**替你删别人的工作负载 |

这个判断的依据是「同一资源名出现两个 socket / 两个上报者」。两个插件同时在跑
时 kubelet 会把容量**相加**，节点看起来有 16 张卡——这是最危险的一种「看起来
更好」的故障。

### 3.4 部署与验收

| Reason | 产出组件 | 含义 | 处置 |
|---|---|---|---|
| `AwaitingFirstRollout` | DaemonSet 类 | 对象刚创建，还没出现任何可用副本 | 正常中间态；超过 2 分钟要看 Pod |
| `ImagePullFailed` | DaemonSet 类 | Pod 事件里有 ErrImagePull/ImagePullBackOff | 离线环境最常见：镜像没导进节点 |
| `PodsNotReady` **字面量** | DaemonSet 类 | 有 Pod 存在但未 Ready | `kubectl -n <ns> describe pod` |
| `NotFound` **字面量** | metrics / nfd / Service 类 | 期望的对象不存在 | 手工删过就去掉 finalizer 重建 policy |
| `ValidationSucceeded` | validator | 验收 Job 成功 | — |
| `ValidationFailed` | validator | 验收 Job 失败（看不到卡或 `test -c` 不过） | 看 Job Pod 日志 |
| `NFDNotInstalled` **字面量** | nodeFeature | 集群里找不到 NFD worker | 装 NFD，或 `nodeFeature.state=ignored` |

`ValidationSucceeded` 出现在 reason 里是刻意的——它让「验收跑过了」和「还没跑」
在 `kubectl get` 的输出里可以区分，而不必去看 Job。

---

## 4. 节点 condition

写在 Node 对象上，由 agent 写、每 20 秒刷新一次。

| Condition | Status | Reason | 含义 |
|---|---|---|---|
| `PPUReady` | `True` | `PPUReady` | device plugin 已注册，preflight 通过 |
| `PPUReady` | `False` | `DriverMissing` | preflight 失败，message 带首条失败原因 |

driver watchdog 复用同一个 condition 类型来写 `gpu.ready` 标签；两者触发源相同
（同一次 `validator.Preflight`），所以**正常情况下不会互相打架**，但如果两个
DaemonSet 的 `scan-period` 相差很大，短暂不一致是可能的。

---

## 5. 事件

| Event | 类型 | 触发 |
|---|---|---|
| `InvalidPolicyName` | Warning | 创建了名字不是 `cluster` 的策略 |
| `PhaseChanged` | Normal / Warning | `phase` 变化；变到 `Error`/`NotReady` 时是 Warning |

`PhaseChanged` 的 message 形如
`phase changed from NotReady to Ready: all enabled components ready`，
直接可以进告警正文。

---

## 6. 已知不一致（v0.1.9）

这一节存在的目的，是让写告警的人不要踩空。

### 6.1 声明了但不会产出的 Reason

以下常量在 `api/v1alpha1` 里定义，但非测试代码中**没有任何产出点**：

| 常量 | 现状 |
|---|---|
| `ReasonDeviceCountMismatch` | 未使用。卡数偏差目前不单独上报 |
| `ReasonPluginNotRegistered` | 未使用。注册失败表现为 `gpu.ready=false` + `DriverMissing` |
| `ReasonSharedControlMissing` | 未使用。共享节点缺失并入 preflight 失败 |
| `ReasonDriverVersionTooOld` | 未使用。版本过低报成 `DriverMissing` |
| `ReasonNotFound` | 常量未被引用；实际用的是字符串字面量 `"NotFound"` |
| `ReasonPodsNotReady` | 同上，字面量 |
| `ReasonStatusFailed` | 同上，字面量 |
| `ReasonDriverMissing` | 常量未被引用；只在节点 condition 里以字面量出现 |

**后果**：告警规则如果严格按常量枚举（例如只匹配
`reason=~"DriverMissing|PluginNotRegistered"`），会漏掉真实发生的
`DriverMissing`（因为它来自 condition 而不是 components），并且永远不会匹配
`PluginNotRegistered`。

**建议**：告警匹配时用**字符串值**而不是常量名，并且对
`components[].reason` 与节点 `condition.reason` 分别建规则。

### 6.2 `NFDNotInstalled` 不在常量表里

`nfd.go:115` 用的是字面量，而 `Reason*` 常量表里没有这个值。它是实际会产出的
reason，写词表时必须以字面量为准。修法：补 `ReasonNFDNotInstalled` 常量。

---

## 7. 告警与看板

`PPUClusterPolicy` 是 CRD，**kube-state-metrics 不覆盖**，所以不能指望
`kube_customresource_*` 出现在指标里。可行的两条路：

### 7.1 节点级（推荐，走标准指标）

节点标签已被 kube-state-metrics 转成指标，无需自定义代码：

```promql
# 有 PPU 但驱动不可用的节点（这是最该告的一条）
kube_node_labels{label_ppu_alibabacloud_com_gpu_installed="true",
                 label_ppu_alibabacloud_com_gpu_ready="false"} == 1

# 曾经有卡、现在掉到 0 的节点
kube_node_labels{label_ppu_alibabacloud_com_gpu_count="0",
                 label_ppu_alibabacloud_com_gpu_installed="true"} == 1
```

标签名里的 `/` 和 `.` 会被替换成 `_`（`ppu.alibabacloud.com/gpu.ready` →
`label_ppu_alibabacloud_com_gpu_ready`），换 prefix 时记得同步改。

**卡数不能这样聚合**：`kube_node_labels` 的标签值是字符串，`gpu.count="8"` 不是
数值 8，无法 `sum()`。要看总卡数，用 7.2 的脚本把它算成一个数字再暴露。

### 7.2 策略级（10 行脚本 + textfile collector）

```bash
#!/bin/sh
# 每分钟跑一次，输出到 node_exporter 的 textfile 目录
set -e
out=/var/lib/node_exporter/textfile/ppu_policy.prom
cat > "$out.$$" <<EOF
ppu_policy_phase{phase="$(kubectl get ppucp cluster -o jsonpath='{.status.phase}')"} 1
ppu_policy_devices $(kubectl get ppucp cluster -o jsonpath='{.status.nodes.devices}')
ppu_policy_components_error $(kubectl get ppucp cluster \
  -o jsonpath='{range .status.components[?(@.state=="Error")]}{.name}{"\n"}{end}' | wc -l)
EOF
mv "$out.$$" "$out"
```

三条规则就够覆盖大部分场景：

```promql
ppu_policy_phase{phase="Error"} == 1                      # 硬故障
ppu_policy_devices < 8 * <expected_nodes>                 # 卡数掉了
ppu_policy_components_error > 0                           # 有组件报错
```

不建议把 `AwaitingFirstRollout` 或 `Blocked` 直接做成告警——它们都是正常的收敛
中间态，只在持续超过 5 分钟后才有意义。
