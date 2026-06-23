# bbr2 包来源与许可证说明

本目录是正统 **BBRv2** 拥塞控制的 Go 实现，移植进 hysteria 的 quic-go（apernet/quic-go）以供
外层载体在跨境高随机丢包链路上取代 Brutal —— BBRv2 既抗随机丢包、又仍响应真实拥塞，
正是该场景所需（hysteria 内置的 BBR1.5 在 >2% 丢包即狠退避，实测不足）。

## 来源

- **直接移植自**：SagerNet/sing-quic 的 `congestion_bbr2/` 包
  （<https://github.com/SagerNet/sing-quic>），许可证 **GNU GPLv3**（见同目录 `LICENSE`）。
- **算法原始出处**：Cloudflare quiche 的 `quiche/src/recovery/gcongestion/bbr2.rs`
  （<https://github.com/cloudflare/quiche>，BSD-3-Clause），各文件头保留了该出处标注。

## 移植改动

相对 sing-quic 原文仅做最小适配（详见提交记录）：

1. 包名 `congestion_bbr2` → `bbr2`，贴合 hysteria 既有 `bbr` 包命名。
2. import 路径 `github.com/sagernet/quic-go/{congestion,monotime}` → `github.com/apernet/quic-go/{congestion,monotime}`
   （两个 quic-go 分叉的 `congestion`/`monotime` 包同源，接口逐字一致）。
3. `bandwidth_sampler.go` 中 `packet.SentTime` → `monotime.Time(0)`：apernet 的 `AckedPacketInfo`
   无 `SentTime` 字段，且该参数在下游 `onPacketAcknowledged` 体内从不被读取（发送时间另从内部状态取），
   故置零行为不变。

## 许可证影响（重要）

hysteria 本体为 MIT。本包整合了 GPLv3 代码，依 GPLv3 的 copyleft，**本 fork 作为合并作品
对外分发时整体适用 GPLv3**（MIT→GPL 方向的并入是被允许的）。分发本 fork 的二进制 / 镜像时，
须保持源码可得（本 fork 公开即满足）并保留本说明与上述许可证声明。
