# 0003 — 模块划分

> 规则：**依赖只能从上往下，不能横向**。`internal/component` 可以依赖 `internal/ppu`，`internal/ppu` 绝不依赖任何组件。

## 1. 包清单

```
cmd/manager          main()：装配 scheme、manager、controller。不含业务逻辑。
cmd/agent            main()：解析 --mode，装配 agent 子系统。不含业务逻辑。

api/v1alpha1         CRD 类型与默认值。纯数据，零依赖（除 apimachinery）。

internal/controller  收敛循环。依赖 api、component、nodeinfo。
internal/component   组件契约 + 八个实现。依赖 api、apply 工具、ppu（只读）。
internal/agent       节点面子系统编排（流水线 + 生命周期 + panic 隔离）。依赖 ppu、deviceplugin、labeler、exporter、topology、validator。
internal/ppu         设备事实层：sysfs、procfs、smi、Rdev 校验、健康分级。零内部依赖。
internal/deviceplugin  gRPC 服务与 kubelet 注册。依赖 ppu（只读 Device 结构）。
internal/labeler     标签计算与 patch。依赖 ppu。
internal/topology    拓扑计算。依赖 ppu。
internal/exporter    指标快照与文本输出。依赖 ppu。
internal/validator   校验规则。依赖 ppu。
internal/nodeinfo    节点分类（是否 PPU 节点、board-type 解析）。依赖 ppu。
internal/version     构建信息。
```

## 2. 依赖矩阵

|  | api | controller | component | agent | ppu | deviceplugin | labeler | topology | exporter | validator |
|---|---|---|---|---|---|---|---|---|---|---|
| api | — | | | | | | | | | |
| controller | ● | — | ● | | ● | | | | | |
| component | ● | | — | | ● | | | | | |
| agent | | | | — | ● | ● | ● | ● | ● | ● |
| ppu | | | | | — | | | | | |
| deviceplugin | | | | | ● | — | | | | |
| labeler | | | | | ● | | — | | | |
| topology | | | | | ● | | | — | | |
| exporter | | | | | ● | | | | — | |
| validator | | | | | ● | | | | | — |

关键约束：

- **`ppu` 是叶子**。它不认识 Kubernetes，只返回结构体。这样它可以被单元测试覆盖，也保证「设备事实」不被控制面污染。
- **`component` 不认识具体实现**。它只依赖 `Component` 接口；八个实现各自 import 自己的 manifest `embed.FS`。新增组件 = 新增一个子包 + 注册一行。
- **`agent` 不认识 controller**。节点面不 watch CRD，它只读环境变量/命令行参数（由 DaemonSet 从策略渲染而来）。这条隔离让节点面可以在没有 RBAC 的情况下运行。

## 3. 各组件的文件归属

每个组件是「一个 Go 文件 + 一个 manifests 目录」，manifest 与代码同目录——这是刻意的：改 DaemonSet 时不需要在两个地方跳。

```
internal/component/
  component.go            # Component 接口、Registry、State 常量
  applier.go              # 模板渲染 + server-side apply + owned-object 清理
├── nfd/        nfd.go + manifests/{nfd-ds.yaml,nodefeaturerule.yaml}
├── driver/     driver.go + manifests/driver-check-ds.yaml
├── deviceplugin/ deviceplugin.go + manifests/plugin-ds.yaml
├── labeler/    labeler.go + manifests/labeler-ds.yaml
├── metrics/    metrics.go + service.yaml
├── exporter/   exporter.go（复用官方 DCGM exporter 镜像 + Service）
├── topology/   topology.go（复用 device plugin DS 的参数）
└── validator/  validator.go + manifests/validator-job.yaml
```

`topology` 没有独立 DaemonSet：它与 device plugin 同一进程、同一 DS（`--mode=all`），只多一个拓扑子系统。manifest 为空，组件只负责在 status 里回报「注解是否已写」。这是「一个二进制多子系统」的直接收益。

## 4. 关键接口

### Component

```go
type Component interface {
    Name() string
    DependsOn() []string
    // Render 返回该组件希望存在的对象集合；controller 负责 diff 与 apply。
    Render(ctx context.Context, policy *v1alpha1.PPUClusterPolicy) ([]client.Object, error)
    // Status 探测实际状态（读集群，不读缓存）。
    Status(ctx context.Context) (v1alpha1.ComponentStatus, error)
}
```

`Render` 返回对象集合而不是「自己 apply」，把「怎么 apply」收敛到 controller 一处。这样想做 dry-run、想把对象写进 `status.renderedObjects` 做审计，都只需要改一处。

### Subsystem（节点面）

```go
type Subsystem interface {
    Name() string
    // Ready 表示该子系统是否具备启动条件（若 false，agent 记录原因并跳过）。
    Ready(ctx context.Context, inv *ppu.Inventory) error
    Run(ctx context.Context) error
}
```

`Ready` 与 `Run` 分离，让 preflight 结论可复用：device plugin 的 `Ready` 就是 `validator.Preflight()`，不重复校验。

### Inventory（设备事实）

```go
type Inventory struct {
    Devices       []Device
    DriverVersion string
    PCIDevices    []PCIDevice   // sysfs 视角
    SMIAvailable  bool
    ScannedAt     time.Time
}
```

`Inventory` 是不可变快照，`Discover(ctx)` 每次返回新的。所有子系统共享同一份快照（agent 每次循环只扫一次），保证标签、资源数、指标三处一致。

## 5. 数据流：一次「数卡」到「可分配」的完整链路

```
1. sysfs.scan()            → PCIDevice[8]（vendor 1ded, class 0302）
2. procfs.read()           → map[minor]{uuid, model}
3. dev.scan()              → /dev/alixpu_ppu* 及 rdev
4. resolve()               → Device[8]（Rdev 交叉校验，未通过者丢弃并记 warning）
5. smi.query()（可选）      → 健康/显存/温度（仅 --sdk-path 时）
6. classifyHealth()        → 每卡 Healthy/Degraded/Unhealthy/Unknown
7. ┬─ deviceplugin.ListAndWatch → 推送 Healthy+Degraded 的 ID 列表
   ├─ labeler.patch           → 写 gpu.count / gpu.installed / gpu.product
   ├─ exporter.snapshot       → 更新 /metrics 快照
   └─ topology.annotate       → 写 NUMA 分组注解
```

第 4 步是整个链路唯一可能「丢卡」的地方，因此每一步丢弃都带 `reason`，最终汇总到 `validator` 报告与节点注解，避免「卡数不对但不知道哪一步丢的」。

## 6. 代码规模预期

| 包 | 行数级 | 说明 |
|---|---|---|
| internal/ppu | ~700 | 解析逻辑最多，测试重点 |
| internal/deviceplugin | ~400 | gRPC + 注册 + socket 监视 |
| internal/controller | ~500 | 状态机与状态聚合 |
| internal/component | ~700（含模板） | 八个组件，多为声明式 |
| internal/agent | ~250 | 流水线与错误隔离 |
| others | ~500 | labeler/topology/exporter/validator |
| **合计** | **~3000** | 单卡场景下这是合理的；MIG/软切分会翻倍 |

如果超过 5000 行而功能没变，说明抽象出了问题——大概率是把「设备发现」写进了每个组件。

仓库当前实测：**48 个 `.go` 文件、约 7400 行（含测试）**。超额部分主要在两处，都不是抽象泄漏：`internal/component` 的渲染器要为 8 个组件各写一份 PodSpec 与状态判定；测试与 `_test.go` 里的 fixture 约 1100 行。`internal/ppu` 的实际行数仍在估算范围内，说明「解析逻辑集中在一个包」这条划分是对的。
