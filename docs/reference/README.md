# 官方 PPU exporter 与内置 exporter 的对比基线

节点标签、注解、condition 和 Pod 环境变量契约见
[`node-contract.md`](node-contract.md)。

`official-ppu-exporter-metrics.txt` 是在官方 `thead-ppu/ppu-exporter`（`:9400`）
运行、一个 Pod 已被分配 1 张 PPU 时抓取的 Prometheus 文本快照，已做脱敏：

- `hostname` / `NodeName` / `node` / `node_name` → `worker-node`
- `UUID` → `GPU-REF-<gpu index>`
- 保留指标名、标签形状、数值和 `pci_bus_id`

`ppu-smi-q-reference.txt` 是同一时刻容器内 `ppu-smi -q` 的关键字段。

## 切回 Operator 后如何比较

```bash
# 1) 官方 exporter（切换前）
kubectl -n thead-ppu run probe-official --rm -i --restart=Never \
  --image=harbor.isuanova.com/t-head/ppu/busybox:1.36 -- \
  sh -c 'wget -qO- http://ppu-exporter.thead-ppu:9400/metrics' > /tmp/official.txt

# 2) Operator 内置 exporter（切换后）
kubectl -n thead-operator run probe-operator --rm -i --restart=Never \
  --image=harbor.isuanova.com/t-head/ppu/busybox:1.36 -- \
  sh -c 'wget -qO- http://ppu-metrics.thead-operator:9402/metrics' > /tmp/operator.txt

# 3) 对比 family 集合和 gpu=0 的数值
python3 hack/compare-exporter-metrics.py \
  docs/reference/official-ppu-exporter-metrics.txt /tmp/operator.txt
```

对比按 `gpu` 标签匹配（不依赖 UUID），因此脱敏后的参考文件可以直接复用。

## 已知差异

| 差异 | 原因 |
|---|---|
| `DCGM_FI_PROF_*`、`GPU_NVLINK_*` | `ppu-smi` 不暴露 profiling；PPU 使用 ICN，不存在 NVLINK |
| `ENC_UTIL` / `DEC_UTIL` | M890P 无编解码引擎指标 |
| `nvidia_gpu_*` | 9 个兼容别名可由现有数据推导，当前未输出；其余 NVIDIA 专属族不适用 |
| `DCGM_CUSTOM_DEV_FB_ALLOCATED` | 官方 exporter 在未挂载 containerd socket 时为 0；内置按显存 used/total 计算 |
| `allocated_num_devices` / `DCGM_CUSTOM_ALLOCATE_MODE` | 官方依赖 pod/container 映射；内置通过 Pod limits 统计 |
| 双 exporter 同时抓取 | 两边都暴露 `DCGM_FI_DEV_*`，Prometheus 会为 8 张卡存 16 条序列；查询请加 `job` 过滤或只启用一个 |
