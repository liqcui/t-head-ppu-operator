# ADR-0001 — 用 Operator 而不是一组 DaemonSet + 文档

- 状态：Accepted（2026-12）
- 决策者：基础设施组

## 背景

现状是 3 个 YAML + 一份 README：device plugin DS、labeler DS、可选 exporter DS。README 列出 5 步部署流程，第 5 步是「验证」，失败时靠人读日志。

## 决策

用一个 Operator（manager + agent）替代手工 YAML 编排。

## 理由

1. **顺序依赖无法用 YAML 表达**：labeler 必须在 device plugin 之前打出 `gpu.ready`，否则插件 DS 的 `desiredNumberScheduled=0`。现在靠 README 让操作者按顺序 apply。
2. **失败不可见**：DS 的 `CrashLoopBackOff` 与「节点无卡所以插件报 0 张卡」在 `kubectl get pods` 里长得一样。
3. **漂移无人管**：手工 `kubectl edit` 后无记录。
4. **验证靠人**：每次升级都要手工跑 smoke test。

以上四点都是 Operator 的经典职责，不是过度设计。

## 代价

- 引入 controller-runtime 依赖（~40MB 二进制约 60MB）；
- 控制面本身成为一个需要运维的组件；
- 需要 CRD（集群级 API 面积增加）。

缓解：控制面不在数据面关键路径（挂了不影响已注册的插件）；所有组件产物仍是普通 DS/Job，可以用 `kubectl get` 直接看。

## 被否决的方案

| 方案 | 否决原因 |
|---|---|
| 保持 YAML，加一个 `verify.sh` | 不解决漂移与顺序 |
| 用 Helm chart + `helmfile` | 无法表达「等上一组件就绪再装下一组件」；离线无仓库 |
| 只用 ArgoCD sync-wave | 需要 ArgoCD，且 sync-wave 只保证 apply 顺序，不保证就绪顺序 |
