# Pod 地图

> 以 Pod 为单位回答三个问题：**它负责什么、它靠什么被调度起来、它和别的 Pod 怎么交接**。
>
> 架构视角的组件依赖见 [0001-system-overview.md](../architecture/0001-system-overview.md)，  
> 这里只讲运维和排障要直接面对的那些对象。

## 0. 一句话

**常驻节点上真正干活的只有 4 个 DaemonSet**（`ppu-agent`、`ppu-node-labeler`、  
`ppu-driver-check`、`ppu-exporter`），另有 1 个可选的特权安装器、1 个跑一次就结束的  
Job，以及 1 个控制面 Deployment。

更关键的一点：**这些 Pod 之间没有任何直接调用**。没有 gRPC 互连、没有共享内存、  
没有谁监听谁。它们全部通过 **6 个共享介质**交接状态 —— 其中最重要的是**节点标签**。  
把这一点记住，后面所有「为什么它没起来」的问题都会变得可推理。

---

## 1. 全景表

| Pod                     | 形态         | 副本              | 调度域（nodeAffinity）                      | 入口               | 一句话职责                                   |
| ----------------------- | ---------- | --------------- | -------------------------------------- | ---------------- | --------------------------------------- |
| `t-head-gpu-operator-*` | Deployment | 2（leader elect） | 任意，容忍所有污点                              | `--leader-elect` | 渲染并 apply 下面所有对象，汇总状态                   |
| `ppu-agent`             | DaemonSet  | 每 PPU 节点 1      | `gpu.ready=true`<br />（driver 关闭时退回四键） | `--mode=all`     | **设备插件 + 内置指标 + 拓扑注解**，三合一              |
| `ppu-node-labeler`      | DaemonSet  | 每 PPU 节点 1      | PPU 存在标签（四键 OR）                        | `--mode=labeler` | 写 `gpu.*` 标签族，**唯一标签写者**                |
| `ppu-driver-check`      | DaemonSet  | 每 PPU 节点 1      | PPU 存在标签（四键 OR）                        | `--mode=driver`  | 校验 KMD，写 `gpu.ready` + `PPUReady`       |
| `ppu-driver-installer`  | DaemonSet  | 每 PPU 节点 1      | PPU 存在标签（四键 OR）                        | `sh -c` 脚本       | 特权加载 `alipci`/`alixpu`/`alixpu_peermem` |
| `ppu-exporter`          | DaemonSet  | 每 PPU 节点 1      | PPU 存在标签（四键 OR）                        | 官方 entrypoint    | 官方 DCGM exporter，`:9400`                |
| `ppu-validator-<hash>`  | Job        | 1 个 Pod（整集群一份）  | `gpu.ready=true`                       | `sh -c` 脚本       | 请求 1 张真卡，验证端到端                          |
| `ppu-metrics`           | Service    | —               | —                                      | —                | 指向 `ppu-agent:9402`                     |
| `ppu-exporter`          | Service    | —               | —                                      | —                | 指向 `ppu-exporter:9400`                  |

「PPU 存在标签（四键 OR）」指下面任意一个为 `true`，四个都试是为了兼容不同装机代次：

```
ppu.alibabacloud.com/device              ← 本 operator 的 NodeFeatureRule
thead.com/ppu.present                    ← CubeStack 装机的 NFD rule
feature.node.kubernetes.io/pci-0302_1ded.present   ← NFD 默认配置
feature.node.kubernetes.io/pci-1ded.present        ← NFD 默认配置
```

> 只认其中一个键是踩过的坑：换装机代次时整批 DaemonSet 会一个节点都调度不上去，  
> 而且**不报错**，只是 `DESIRED=0`。

---

## 2. 逐个 Pod

### 2.1 `t-head-gpu-operator` —— 控制面

```
Deployment / 2 副本 / system-cluster-critical / 容忍所有污点
镜像  harbor.isuanova.com/t-head/ppu/t-head-gpu-operator:v0.1.9
端口  8080 metrics（自身）/ 8081 healthz+readyz
SA    ppu-operator（唯一能操作 DaemonSet/Job/Node 的账号）
```

**做什么**：watch `PPUClusterPolicy`，按固定顺序对 8 个组件逐个 `Render → Apply`，  
然后读实际状态回写 `status.components[]`。它**不在数据通路上** —— 挂了不影响已有 Pod  
跑业务，只影响自愈和状态上报。所以是 2 副本 + leader election。

**关键行为**：固定 30s requeue 做漂移检测。有人手删了 DaemonSet，最多 30s 后重建。

### 2.2 `ppu-agent` —— 节点上最重要的一环

```
DaemonSet / --mode=all / hostNetwork / privileged / 端口 9402
hostPath  /dev(rw)、/var/lib/kubelet/device-plugins(创建)、/sys(ro)、
          /proc/driver/alixpu → /host/proc/driver/alixpu(ro)、/etc/ppu(ro, 可缺)
```

`--mode=all` 里跑**三个子系统**，共用一个进程、一份 inventory 快照：

| 子系统           | 做什么                                                                    | 产出                                   |
| ------------- | ---------------------------------------------------------------------- | ------------------------------------ |
| device-plugin | 向 kubelet 注册 `alibabacloud.com/ppu`，`ListAndWatch` 推设备列表，`Allocate` 分配 | 节点容量 + `/dev/alixpu_ppu*` 注入容器       |
| 内置 exporter   | DCGM 兼容指标                                                              | `:9402/metrics`                      |
| topology      | 读 sysfs 的 PCIe/NUMA 关系                                                 | 节点注解 `ppu.alibabacloud.com/topology` |

**它为什么必须 privileged + hostNetwork**：device plugin 要往  
`/var/lib/kubelet/device-plugins/` 写 unix socket 让 kubelet 反向连回来，  
还要能打开 `/dev/alixpu*`。某些发行版的 device cgroup 会拒掉 `/dev/alixpu-caps`。

**它的调度闸门最严**：默认只在 `gpu.ready=true` 的节点上跑。也就是说  
**驱动没验过，这个 Pod 根本不会被调度上去** —— 这是设计意图，不是 bug。  
如果把 `spec.driver.state` 设成 `disabled`，闸门退回四键 OR。

> 排障含义：节点上根本没有 `ppu-agent` 的 Pod 时，先看 `gpu.ready`  
> 这个标签，而不是看这个 DaemonSet 本身。

### 2.3 `ppu-node-labeler`

```
DaemonSet / --mode=labeler / 非特权 / scan 30s
hostPath  /dev(ro)、/sys(ro)、/proc/driver/alixpu(ro)、/etc/ppu(ro, 可缺)
```

**做什么**：把本机事实写成节点标签，每 30s 重算一次，只在变化时 patch。

写入的完整标签族：

| 标签              | 取值                                    | 来源                                       |
| --------------- | ------------------------------------- | ---------------------------------------- |
| `gpu.installed` | `true`/`false`                        | 可分配卡数 > 0                                |
| `gpu.count`     | `0..N`                                | 可分配卡数（**不等于容量**，见下）                      |
| `gpu.product`   | `M890P` 等                             | facts 优先，否则从板型推断                         |
| `gpu.board`     | 板型串                                   | inventory                                |
| `gpu.family`    | `gpgpu2` 等                            | **只来自 facts**，运行时探测不到                    |
| `gpu.memory`    | `64GiB` 等                             | facts 优先，否则从 MiB 换算                      |
| `gpu.mode`      | `passthrough`/`vfio`/`unbound`/`none` | 绑定驱动                                     |
| `gpu.allocated` | `0..N`                                | 统计所有 Pod 的 `alibabacloud.com/ppu` limits |
| `gpu.free`      | `0..N`                                | `count - allocated`                      |
| `vendor`        | `t-head`                              | 常量                                       |

**两个容易误读的点**：

- `gpu.count` 是**可分配**卡数，不是节点容量。容量在 `Node.Status.Allocatable`，  
  那是 kubelet 记的账。调度吃的是容量，不是这个标签。
- `gpu.allocated`/`gpu.free` 是 labeler 自己数 Pod limits 算出来的，  
  **Kubernetes 不会因为 Pod 调度成功就把 Allocatable 减掉** —— 容量恒定，  
  实时余量只能靠这两个标签看。

**为什么不依赖 driver**：KMD 坏掉时它还得能写 `installed=false`，这是它  
`DependsOn() == nil` 的唯一原因。

### 2.4 `ppu-driver-check` —— 闸门的守门人

```
DaemonSet / --mode=driver / 非特权 / scan 20s
hostPath  /sys(ro)、/proc/driver/alixpu(ro)、/dev(ro)、/etc/ppu(ro, 可缺)
```

**做什么**：周期性校验三件事 —— 内核模块是否齐全、可分配卡数是否 > 0、  
preflight 是否通过（含最低驱动版本）。三者全过才写 `gpu.ready=true`。

产出：

```
节点标签  ppu.alibabacloud.com/gpu.ready=true|false
          ppu.alibabacloud.com/gpu.driver.major|minor|patch
节点条件  PPUReady=True  reason=DriverReady
          PPUReady=False reason=DriverMissing（message 里写缺哪个模块）
```

**它是整条链的闸门**：`ppu-agent` 和 `ppu-validator` 的 nodeAffinity 都在等这个标签。  
它说 false，后面全都不动。

> 这也是「节点有 8 张卡但 Pod 永远 Pending」最常见的根因：不是卡的问题，  
> 是 `gpu.ready` 卡在 false，`ppu-agent` 从来没被调度上去，容量一直是 0。

### 2.5 `ppu-driver-installer` —— 可选的特权安装器

```
DaemonSet / privileged / 可写 rootfs / 容忍所有污点
仅在 spec.driver.mode = auto | managed 时渲染
hostPath  /lib/modules、/lib/firmware、/usr/src(创建)、/var/lib/dkms(创建)、
          /etc、/dev、/sys、/proc(ro)、/opt/ppu-driver(创建)
默认镜像  harbor.isuanova.com/t-head/ppu/busybox:1.36
```

**做什么**：`/sys/module/alixpu/version` 存在就直接 `sleep`（**幂等**，  
宿主机已有驱动时不动它）；否则先跑 `/opt/ppu-driver/install.sh`（如果有），  
再退回 `modprobe`/`insmod` 三个模块。装不上就退出非零 → CrashLoopBackOff，  
故障自己暴露。

**默认不启用**。参考环境的 KMD 由装机镜像提供，`mode=host` 下这个 DaemonSet  
根本不存在。

### 2.6 `ppu-exporter` —— 官方指标

```
DaemonSet / privileged / 可写 rootfs / 端口 9400
镜像  harbor.isuanova.com/t-head/acs/gpu-prometheus-exporter-ppu:...
hostPath  /opt/PPU_SDK(ro)、/dev、/sys(ro)
          + 可选 /var/lib/kubelet/pod-resources、containerd.sock（配 podResources: true）
```

**做什么**：跑官方 AI Stack/DCGM exporter，指标集比内置的丰富。启动脚本会补一个  
`libdcgm.so.3 → libdcgm.so.4` 的软链，官方 entrypoint 硬要求 `.so.4`。

**和 `ppu-agent:9402` 的关系**：两套独立，**可以同时跑**。两个都暴露 `DCGM_FI_DEV_*`，  
Prometheus 会为同一张卡存两条序列，查询要加 `job` 过滤，或者只开一个。  
详见 [official-vs-operator.md](official-vs-operator.md)。

**注意它的闸门比 `ppu-agent` 松**：只看四键 OR，**不看 `gpu.ready`**。  
所以驱动坏掉时它仍会在跑，并暴露一堆失败指标 —— 这恰好是有用的。

### 2.7 `ppu-validator-<hash>` —— 唯一验证「整条链」的 Job

```
Job / 1 个 Pod / backoffLimit=1 / ActiveDeadlineSeconds=300 / TTL=3600
镜像  默认 harbor.isuanova.com/t-head/ppu/busybox:1.36（**不是** agent 镜像）
调度  gpu.ready=true 且 requests: alibabacloud.com/ppu: 1
```

脚本就四行：

```sh
ls -l /dev/alixpu*
test -c /dev/alixpu          # 字符设备，不是同名普通文件
test -c /dev/alixpu_ctl
ls /dev/alixpu_ppu* >/dev/null
```

**为什么用 `test -c` 而不是 `ls`**：一个同名普通文件能骗过 `ls`，  
但第一次 ioctl 就会失败。这是唯一能证明「KMD → 插件 → kubelet → CRI → 容器」  
全链路通了的检查；`ppu-driver-check` 只证明了宿主机侧。

**Job 名带 spec 哈希**（`ppu-validator-1a2b3c4d`）：Job 不可变，任何改动  
（镜像、args、resources、tolerations）都必须产生新名字，否则策略一改就永远  
`field is immutable`。`TTL=3600` 让跑完的 Job 一小时自动清理，不然每次升级  
都会攒一个。

> **`--mode=validator` 不参与这条链路**。CRD 的 validator 组件渲染的是 busybox  
> 脚本；agent 的 validator 模式只服务手动运行和 `ppu-doctor` 式排障。

### 2.8 两个 Service

| Service        | 选择器                | 端口   | 用途                                    |
| -------------- | ------------------ | ---- | ------------------------------------- |
| `ppu-metrics`  | `app=ppu-agent`    | 9402 | 给 Prometheus 一个稳定入口，不用 hostNetwork IP |
| `ppu-exporter` | `app=ppu-exporter` | 9400 | 同上，官方 exporter                        |

两个 DaemonSet 的 Pod 模板上都带 `prometheus.io/scrape=true` 注解，  
所以 Service 和注解抓取两种方式都能用。

### 2.9 不属于本 operator、但强依赖的 `nfd-worker`

`nodeFeature` 组件**不创建任何 Pod**，只创建一个 `NodeFeatureRule/ppu-detection`。  
真正执行规则、往节点写 `ppu.alibabacloud.com/device=true` 的是集群里已有的 NFD worker  
（参考环境在 `nfd-operator` 命名空间，名字 `node-feature-discovery-worker`）。

`nodeFeature` 的 `Status()` 会去找这个 DaemonSet。找不到就报  
`NFDNotInstalled`，并指向 `deploy/nfd/`。**这是刻意做成显性失败** ——  
比「写了一条没人读的规则、所有节点都没有设备标签、然后所有组件零副本」好得多。

---

## 3. 依赖：谁等谁

组件级的收敛顺序（`DependsOn()` 的真实返回值，不是示意图）：

```
nodeFeature ──► driver ──► devicePlugin ──┬──► topology    无对象，只验注解
                                          ├──► metrics     Service → ppu-agent:9402
                                          ├──► exporter    DS + Service :9400
                                          └──► validator   Job ◄── labeler
labeler ──────────────────────────────────────────────────────┘
```

读法：

- **`nodeFeature` 和 `labeler` 没有前置**。前者是根；后者不依赖任何组件，  
  因为 KMD 坏了它还得能写 `installed=false`。
- **`driver` 是唯一闸门**。它 NotReady，`devicePlugin` 直接进 `Blocked`，  
  `Apply` 都不会执行 —— 注意 `Blocked` 意味着**对象根本没创建**，  
  不是创建了但没起来。
- **`topology` / `metrics` / `exporter` 三者平级**，都依赖 `devicePlugin`，  
  可以并行收敛。
- **`validator` 是唯一双依赖的**（`devicePlugin` + `labeler`）：它既要卡可分配，  
  也要标签就位。

对应的 Pod 层视图：

```
ppu-node-labeler ──┐
                   ├──► ppu-validator-xxxx ──请求──► alibabacloud.com/ppu: 1
ppu-agent ─────────┘                                （容量由 ppu-agent 提供）

ppu-driver-check ──写 gpu.ready=true──► ppu-agent 的 nodeAffinity
                                   └──► ppu-validator 的 nodeAffinity
```

---

## 4. 交互：Pod 之间怎么交接

### 4.1 六个共享介质

| # | 介质                                           | 写者                                  | 读者                                       |
| - | -------------------------------------------- | ----------------------------------- | ---------------------------------------- |
| A | **节点标签**                                     | labeler / driver-check / NFD worker | 各 DS 的 nodeAffinity、operator status、用户调度 |
| B | **节点条件 `PPUReady`**                          | driver-check、ppu-agent（见 §7.1）      | `kubectl describe node`、外部告警             |
| C | **节点注解 `topology`**                          | ppu-agent                           | 官方 `ppu-scheduler`、自建调度插件                |
| D | **`/etc/ppu/node-facts.json`**               | **装机镜像**（不是任何 Pod）                  | driver-check / labeler / ppu-agent       |
| E | **主机设备 `/dev`、`/sys`、`/proc/driver/alixpu`** | 内核驱动                                | 所有 agent Pod（只读为主）                       |
| F | **kubelet device-plugin socket**             | ppu-agent（建 socket）                 | kubelet（反向连接）                            |


### 4.2 读写矩阵

`●` 写，`○` 读。

|                       | A 标签          | B 条件 | C 拓扑注解 | D facts | E 设备 | F socket | 9402 | 9400 |
| --------------------- | ------------- | ---- | ------ | ------- | ---- | -------- | ---- | ---- |
| `ppu-driver-check`    | ● `gpu.ready` | ●    |        | ○       | ○    |          |      |      |
| `ppu-node-labeler`    | ● `gpu.*` 全族  |      |        | ○       | ○    |          |      |      |
| `ppu-agent`           |               | ●    | ●      | ○       | ○●   | ● 注册     | ●    |      |
| `ppu-exporter`        |               |      |        |         | ○    |          |      | ●    |
| `ppu-validator`       |               |      |        |         | ○    |          |      |      |
| `t-head-gpu-operator` | ○ 汇总          | ○    | ○ 计数   |         |      |          |      |      |

三个值得单独说的：

**D · facts 文件是三读零写。** `/etc/ppu/node-facts.json` 由装机镜像产出，  
三个 agent 都只读。`gpu.family` 和 `gpu.memory` 只有它能提供 —— 运行时探测不到。  
文件缺失不会让 Pod 起不来（hostPath 用 `DirectoryOrCreate`），只是这两个标签不出现。

**E · 设备节点是唯一真正的"物理"交接。** `ppu-agent` 以 rw 挂 `/dev`，  
其余全 ro。容器里看到的 `/dev/alixpu_ppu3` 是 `Allocate` 返回的设备白名单放行的结果。

**F · 这是全系统唯一一次反向连接。** `ppu-agent` 建 socket 后调 kubelet 的  
`Register`，kubelet 再连回来。kubelet 重启会导致 socket 失效，agent 需要重新注册。

### 4.3 三条关键因果链

```
① 驱动不通 → 整条链停摆
   KMD 缺失 ──► ppu-driver-check 写 gpu.ready=false
             ──► ppu-agent 的 nodeAffinity 不满足 ──► 零副本 ──► 容量 0
             ──► ppu-validator 同样调度不上 ──► Job Pending 到超时失败

② 插件没注册 → 卡在，但用不了
   ppu-agent Running 但 Register 失败 ──► 容量 0 ──► 业务 Pod Pending
   （现象和①一样，区别是节点上**有** ppu-agent 的 Pod）

③ 标签与容量不同步
   labeler 每 30s 写 gpu.count，ppu-agent 每 5s 推设备列表
   ──► gpu.count 可能比 Allocatable 晚最多 30s
   ──► 用标签做调度判断的自建逻辑要容忍这个窗口
```

---

## 5. 一个节点从装完到能跑业务

```
T+0    装机镜像写入 /etc/ppu/node-facts.json，装好 alixpu 模块
T+?    NFD worker 扫 PCI ──► pci-0302_1ded.present=true（或 CubeStack 写 thead.com/ppu.present）
T+?    operator 看到新标签 ──► NodeFeatureRule 生效 ──► ppu.alibabacloud.com/device=true
       ├─► ppu-node-labeler 调度成功（四键命中）──► 30s 内写 gpu.installed/count/product
       ├─► ppu-driver-check 调度成功（四键命中）──► 20s 内写 gpu.ready=true
       └─► ppu-exporter 调度成功（四键命中）──► 9400 开始出指标
T+?    gpu.ready=true ──► ppu-agent 调度成功 ──► 向 kubelet 注册
       ──► Node.Allocatable 出现 alibabacloud.com/ppu: 8
       ──► 60s 内写 topology 注解
T+?    operator 的 validator 组件收敛 ──► 创建 ppu-validator-<hash>
       ──► 请求 1 张卡 ──► 容器里 test -c 通过 ──► Job Complete
       ──► policy.status.phase = Ready，业务 Pod 可以调度
```

最关键的两个等待点：**四键命中**（决定三个 DS 能不能起来）和  
**`gpu.ready=true`**（决定 `ppu-agent` 能不能起来）。

---

## 6. 排障：按现象定位到 Pod

| 现象                            | 先看                    | 命令                                                                                            |
| ----------------------------- | --------------------- | --------------------------------------------------------------------------------------------- |
| 节点没有 `alibabacloud.com/ppu`   | `ppu-agent` 是否存在      | `kubectl get ds -n thead-operator ppu-agent`<br />`kubectl get pod -n thead-operator -o wide` |
| `ppu-agent` 零副本               | `gpu.ready` 标签        | `kubectl get nodes -L ppu.alibabacloud.com/gpu.ready`                                         |
| `gpu.ready=false`             | `ppu-driver-check` 日志 | `kubectl logs -n thead-operator ds/ppu-driver-check`                                          |
| 所有 agent DS 都是 0 副本           | 四键是否有一个为 true         | `kubectl get node <n> -o jsonpath='{.metadata.labels}'`                                       |
| 标签有但容量没有                      | `ppu-agent` 注册日志      | `kubectl logs -n thead-operator ds/ppu-agent`                                                 |
| `gpu.count` 和 Allocatable 不一致 | 等 30s 再看，或查 labeler   | `kubectl logs -n thead-operator ds/ppu-node-labeler`                                          |
| validator Job 一直 Pending      | 是否真有可分配卡              | `kubectl describe job -n thead-operator <job>`                                                |
| validator Job 失败              | 容器里到底有没有设备            | `kubectl logs -n thead-operator job/<job>`                                                    |
| 9400 有指标、9402 没有              | 两个 exporter 不同闸门      | `curl <node>:9400/metrics` 与 `curl <node>:9402/metrics`                                       |
| 组件 `Blocked`                  | 上游是谁                  | `kubectl get ppuclusterpolicy cluster -o jsonpath='{.status.components}'`                     |

---

## 7. 一个已知问题：`PPUReady` 有两个写者

写文档时对着代码核出来的，不是功能缺陷，但会让告警抖动。

| 写者                 | 触发                             | reason                          |
| ------------------ | ------------------------------ | ------------------------------- |
| `ppu-driver-check` | `runDriver` 每 20s              | `DriverReady` / `DriverMissing` |
| `ppu-agent`        | `runDevicePlugin` 每次 preflight | `PPUReady` / `DriverMissing`    |

两者最终都调 `labeler.PatchCondition`，而它对 `Type` 是硬编码 `PPUReady` 的，  
语义是「覆盖」。判断条件高度重叠（都看 preflight），所以平时结论一致；  
但当一边通过、另一边因故不通过时，会 5s/20s 交替覆盖，`LastTransitionTime` 反复变化，  
按 condition 做的告警会抖。

`labeler.go` 里那句注释「Only the node-side agent knows what kubelet actually  
accepted, so the condition is written here」说明**设计意图是让 agent 独占**，  
`runDriver` 里那次调用是历史遗留。

**最小修法**：`runDriver` 不再写 condition，只写 `gpu.ready` 标签；  
condition 交给 `ppu-agent`（它才真正知道 kubelet 接受了什么）。

---

## 8. 相关文档

| 想知道                      | 看                                                                                                  |
| ------------------------ | -------------------------------------------------------------------------------------------------- |
| 通用原理：发现、上报、分配、健康检查怎么工作   | [../guides/gpu-operator-and-device-plugin.html](../guides/gpu-operator-and-device-plugin.html)     |
| 组件依赖图、一次 Reconcile 的完整流程 | [../architecture/0001-system-overview.md](../architecture/0001-system-overview.md)                 |
| 组件状态机的五种状态、三种故障路径        | [../architecture/0004-lifecycle-state-machine.md](../architecture/0004-lifecycle-state-machine.md) |
| 包级依赖矩阵、数据流               | [../architecture/0003-module-division.md](../architecture/0003-module-division.md)                 |
| 每个字段的默认值与渲染结果            | [crd-api.md](crd-api.md)                                                                           |
| 节点上会多出哪些标签/注解/条件         | [node-contract.md](node-contract.md)                                                               |
| 状态里每个 reason 什么意思        | [status-vocabulary.md](status-vocabulary.md)                                                       |
