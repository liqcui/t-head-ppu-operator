# 官方 PPU exporter vs 内置 exporter（v0.1.9 对比快照）

参考快照：`official-ppu-exporter-metrics.txt`（官方 `:9400`，已脱敏）。
实时快照：内置 exporter `:9402`，`ppu-smi_available=1`。

## Family 数量

| | 数量 |
|---|---:|
| 官方 exporter | 53 |
| 内置 exporter v0.1.9 | 39 |
| 共同 family | 28 |
| 官方独有 | 25 |
| 内置独有 | 11 |

官方独有（当前明确不做）：

- `DCGM_FI_PROF_*`：SM active/occupancy、DRAM active、NVLINK profiling；`ppu-smi` 不暴露。
- `GPU_NVLINK_*` / `NVLINK_*`：PPU 使用 ICN，不是 NVLINK。
- `DCGM_FI_DEV_ENC_UTIL` / `DEC_UTIL`：M890P 无编解码引擎指标。
- `nvidia_gpu_*`：NVIDIA 专属兼容族。

内置独有：

```text
DCGM_FI_DEV_FB_TOTAL
DCGM_FI_DEV_ECC_UNCORRECTED
DCGM_FI_DEV_REMAPPED_FAILURE
DCGM_FI_DEV_PCIE_LINK_GEN
ppu_devices_total
ppu_devices_free
ppu_device_health
ppu_pci_devices_total
ppu_smi_available
ppu_exporter_up
ppu_exporter_last_scrape_timestamp_seconds
```

## 关键数值（同一时刻/同一卡）

| 指标 | 官方 | 内置 |
|---|---:|---:|
| `DCGM_CUSTOM_DEV_FB_TOTAL` | 147456 | 147456 |
| `DCGM_FI_DEV_FB_USED` | 125590 | 125591 |
| `DCGM_FI_DEV_FB_FREE` | 21865 | 21865 |
| `DCGM_FI_DEV_BAR1_TOTAL` | 147456 | 147456 |
| `DCGM_FI_DEV_BAR1_USED` | 125590 | 125591 |
| `DCGM_FI_DEV_GPU_TEMP` | 39 | 39 |
| `DCGM_FI_DEV_MEMORY_TEMP` | 43 | 43 |
| `DCGM_FI_DEV_POWER_USAGE` | 222.38 | 222.53 |
| `DCGM_FI_DEV_SM_CLOCK` | 1300 | 1300 |
| `DCGM_FI_DEV_MEM_CLOCK` | 1600 | 1600 |
| `DCGM_FI_DEV_APP_SM_CLOCK` | 1300 | 1300 |
| `DCGM_FI_DEV_APP_MEM_CLOCK` | 1600 | 1600 |
| `DCGM_FI_DEV_VIDEO_CLOCK` | 925 | 925 |
| `DCGM_FI_DEV_PCIE_LINK_WIDTH` | 16 | 16 |
| `DCGM_FI_DEV_RETIRED_SBE/DBE` | 0/0 | 0/0 |
| `DCGM_FI_DEV_CLOCK_THROTTLE_REASONS` | 0 | 0 |
| `DCGM_FI_DEV_GPU_UTIL` | 0 | 0 |
| `DCGM_FI_DEV_MEM_COPY_UTIL` | 85 | 85 |
| `DCGM_FI_DEV_XID_ERRORS` | 0 | 0 |
| `allocated_num_devices` | 0（pod 映射未启用） | 0（当前无 Pod） |
| `DCGM_CUSTOM_ALLOCATE_MODE` | 0 | 0 |
| `ppu_devices_free` | — | 8 |

`DCGM_FI_PROF_PCIE_TX_BYTES` 在参考快照中为 29696000，复抓时为 0；该指标随 PCIe 流量变化，不是稳定值。

## 已知差异及原因

| 差异 | 原因 |
|---|---|
| `DCGM_CUSTOM_DEV_FB_ALLOCATED`：官方 0，内置 ~0.85 | 官方依赖 DCGM custom/pod 映射；内置用 used/total |
| `allocated_num_devices`：官方需要 pod 映射 | 内置通过 Pod limits 统计；需要 `pods list` RBAC |
| `DCGM_FI_DEV_ENC_UTIL`、`DEC_UTIL`、NVLINK、profiling | 硬件/SDK 不暴露，或 PPU 使用 ICN |
| `nvidia_gpu_*` | NVIDIA 专属 |

## 切回 Operator 后复跑

```bash
kubectl -n thead-operator run probe --rm -i --restart=Never \
  --image=harbor.isuanova.com/t-head/ppu/busybox:1.36 -- \
  sh -c 'wget -qO- http://ppu-metrics.thead-operator:9402/metrics' > /tmp/operator.txt
python3 hack/compare-exporter-metrics.py \
  docs/reference/official-ppu-exporter-metrics.txt /tmp/operator.txt
```
