// ⚠️ 同 repro_test.go：本文件是「简化仿真」对照，【不是】生产行为的权威证明。
// 仿真在本仓 carrier-bbr2 调查中两次误判（说卡死/说已修，均与 docker 真实管道相反）。
// 裁决一律以 docker EARLY_NETEM 真实嵌套管道为准（见 Toolkit design.md §6）。
package bbr2

import (
	"sort"
	"testing"
	"time"

	"github.com/apernet/hysteria/core/v2/internal/congestion/bbr"
	"github.com/apernet/quic-go/congestion"
	"github.com/apernet/quic-go/monotime"
)

// 本文件用「忠实 apernet 发送门控」的端到端仿真,对比 bbr2 与内置 bbr(BBR1.5)在
// 高 RTT(180ms)、0 丢包链路上的 STARTUP ramp。内置 bbr 是"同环境能跑"的参照物:
// 它从 minRtt==0 起步、用第一笔真实样本建立 minRtt,所以 STARTUP 正常翻倍。
//
// 本仿真守护的是「minRtt 首样本采纳」这一项修复:NewBBR2Sender 硬编码初始 minRtt=100ms,
// 纯「只下调」滤波器在真实 RTT(180ms)>100ms 时不会采纳更大的真实值,使 targetCwnd=2×bw×minRtt
// 偏小、cwnd 增长门控 `cwnd<targetCwnd` 关闭、STARTUP ramp 受阻;加 sampled 标志采纳第一笔真实
// 样本后,bbr2 与内置 bbr 一样 ~1.8s 打满 50Mbps。
//
// ⚠️ 勿与 docker 现象混为一谈:docker 测试台曾见 bbr2 ~1.14Mbps,那是【另一个独立原因】——
// 测试台 EARLY_NETEM=0 让载体握手在无延迟回环上完成、采到假低 minRtt(147µs)污染启动窗口,
// 与此处的 100ms 硬编码无关,也不是本仿真能复现的。docker 行为一律见 Toolkit design.md §6.2/§6.3。

// ccUnderTest 是 bbr2 与内置 bbr 共有的最小接口,用于同一驱动下对比 ramp。
type ccUnderTest interface {
	OnPacketSent(sentTime monotime.Time, bytesInFlight congestion.ByteCount, pn congestion.PacketNumber, bytes congestion.ByteCount, retransmittable bool)
	OnCongestionEventEx(priorInFlight congestion.ByteCount, eventTime monotime.Time, acked []congestion.AckedPacketInfo, lost []congestion.LostPacketInfo)
	HasPacingBudget(now monotime.Time) bool
	TimeUntilSend(bytesInFlight congestion.ByteCount) monotime.Time
	CanSend(bytesInFlight congestion.ByteCount) bool
	GetCongestionWindow() congestion.ByteCount
	SetRTTStatsProvider(provider congestion.RTTStatsProvider)
}

type rampSample struct {
	tMs     int64
	cwndPkt int64
	mbps    float64
}

// runApernetSim 忠实 apernet 发送门控:发包同时受 cwnd(CanSend) 与 pacing(HasPacingBudget) 约束,
// 无法发时把时钟推进到 TimeUntilSend 或下一个 ACK 到达更早者。瓶颈对包做串行化(serialization),
// 接收端按 acksPerFrame 聚合成 ACK 帧(batch,shared rcvTime)回传。返回 ramp 曲线。
func runApernetSim(cc ccUnderTest, mss congestion.ByteCount, rtt time.Duration, bottleneckBps uint64, dur time.Duration, acksPerFrame int) []rampSample {
	cc.SetRTTStatsProvider(&fakeRTTStats{minRTT: rtt, smoothedRTT: rtt, latestRTT: rtt})
	nsPerByte := float64(time.Second) / float64(bottleneckBps)

	start := monotime.Time(time.Now().UnixNano())
	clock := start
	var pn congestion.PacketNumber
	var bif congestion.ByteCount
	var bottleneckBusyUntil = start

	type arr struct {
		pn      congestion.PacketNumber
		arrived monotime.Time
	}
	var pending []arr
	type deliv struct {
		at    monotime.Time
		bytes congestion.ByteCount
	}
	var delivered []deliv

	var res []rampSample
	lastLog := start
	deadline := start + monotime.Time(dur)

	flushReady := func() {
		sort.Slice(pending, func(i, j int) bool { return pending[i].arrived < pending[j].arrived })
		var ready []arr
		for len(pending) > 0 && pending[0].arrived <= clock {
			ready = append(ready, pending[0])
			pending = pending[1:]
		}
		for i := 0; i < len(ready); {
			j := i + 1
			for j < len(ready) && j-i < acksPerFrame {
				j++
			}
			rcv := ready[j-1].arrived
			acked := make([]congestion.AckedPacketInfo, 0, j-i)
			for k := i; k < j; k++ {
				acked = append(acked, congestion.AckedPacketInfo{PacketNumber: ready[k].pn, BytesAcked: mss, ReceivedTime: rcv})
			}
			cc.OnCongestionEventEx(bif, rcv, acked, nil)
			bif -= mss * congestion.ByteCount(j-i)
			delivered = append(delivered, deliv{rcv, mss * congestion.ByteCount(j-i)})
			i = j
		}
	}

	for clock < deadline {
		canCwnd := cc.CanSend(bif)
		canPace := cc.HasPacingBudget(clock)
		if canCwnd && canPace {
			pn++
			cc.OnPacketSent(clock, bif, pn, mss, true)
			bif += mss
			depart := clock
			if bottleneckBusyUntil > depart {
				depart = bottleneckBusyUntil
			}
			bottleneckBusyUntil = depart + monotime.Time(time.Duration(nsPerByte*float64(mss)))
			pending = append(pending, arr{pn, bottleneckBusyUntil + monotime.Time(rtt)})
			continue
		}

		next := deadline
		if len(pending) > 0 {
			sort.Slice(pending, func(i, j int) bool { return pending[i].arrived < pending[j].arrived })
			if pending[0].arrived < next {
				next = pending[0].arrived
			}
		}
		if canCwnd && !canPace {
			tus := cc.TimeUntilSend(bif)
			if tus > clock && tus < next {
				next = tus
			}
		}
		if next <= clock {
			next = clock + monotime.Time(time.Microsecond)
		}
		clock = next
		flushReady()

		if clock-lastLog >= monotime.Time(200*time.Millisecond) {
			lastLog = clock
			cut := clock - monotime.Time(rtt)
			var recent congestion.ByteCount
			for _, d := range delivered {
				if d.at >= cut {
					recent += d.bytes
				}
			}
			res = append(res, rampSample{
				tMs:     int64((clock - start) / monotime.Time(time.Millisecond)),
				cwndPkt: int64(cc.GetCongestionWindow() / mss),
				mbps:    float64(recent) * 8 / rtt.Seconds() / 1e6,
			})
		}
	}
	return res
}

// timeToReach 返回吞吐首次达到 targetMbps 的毫秒时刻,未达到返回 -1。
func timeToReach(r []rampSample, targetMbps float64) int64 {
	for _, s := range r {
		if s.mbps >= targetMbps {
			return s.tMs
		}
	}
	return -1
}

// TestHeadToHeadBBR2VsBBR：同一 apernet 忠实驱动下,断言 bbr2 的 STARTUP ramp 不慢于内置 bbr 太多。
// 这是 minRtt 首样本采纳修复的回归测试:修复前 bbr2 在 6s 内打不满,修复后与内置 bbr 同级。
func TestHeadToHeadBBR2VsBBR(t *testing.T) {
	const mss = congestion.ByteCount(1252)
	rtt := 180 * time.Millisecond
	bottleneck := uint64(50 * 1000 * 1000 / 8)
	line := 50.0 // Mbps 线速
	dur := 6 * time.Second

	for _, acksPerFrame := range []int{1, 2, 8} {
		b2 := NewBBR2Sender(DefaultClock{}, mss, 0, false)
		r2 := runApernetSim(b2, mss, rtt, bottleneck, dur, acksPerFrame)

		b1 := bbr.NewBbrSender(bbr.DefaultClock{}, mss, bbr.ProfileStandard)
		r1 := runApernetSim(b1, mss, rtt, bottleneck, dur, acksPerFrame)

		t2 := timeToReach(r2, line*0.95)
		t1 := timeToReach(r1, line*0.95)
		fin2 := r2[len(r2)-1].mbps
		t.Logf("acksPerFrame=%d: bbr2 达 95%%线速@%dms(末 %.1fMbps) | 内置bbr@%dms",
			acksPerFrame, t2, fin2, t1)

		// bbr2 必须在 dur 内打满 95% 线速(修复前根本到不了)。
		if t2 < 0 {
			t.Fatalf("acksPerFrame=%d: bbr2 在 %v 内未达 95%%线速(末 %.1fMbps),STARTUP 卡死回归",
				acksPerFrame, dur, fin2)
		}
		// 且不应比内置 bbr 慢一个数量级(允许 3×宽容,内置 bbr ~1.6s)。
		if t1 > 0 && t2 > t1*3 {
			t.Fatalf("acksPerFrame=%d: bbr2 ramp(%dms)显著慢于内置 bbr(%dms)", acksPerFrame, t2, t1)
		}
	}
}
