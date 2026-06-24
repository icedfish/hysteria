// ⚠️ 本文件是「简化仿真」回归测试，仅守护 minRtt/round-trip 两处修复在受控喂入下不回退。
// 它【不是】生产行为的权威证明：不跑真实 pacer/发送门控、不建真实 QUIC、不含丢包模型，
// 也复现不了真实链路的 netem 时序。本仓 carrier-bbr2 调查中，这类仿真曾两次给出与 docker
// 真实嵌套管道相反的结论（一次误判卡死、一次误判已修）。BBR2 任何行为判定 MUST 以
// docker EARLY_NETEM 真实管道为准（见 Toolkit design.md §6），仿真只用于定位、不用于裁决。
package bbr2

import (
	"testing"
	"time"

	"github.com/apernet/quic-go/congestion"
	"github.com/apernet/quic-go/monotime"
)

// fakeRTTStats 是一个最小的 RTTStatsProvider，喂给 bbr2 固定的 RTT。
type fakeRTTStats struct {
	minRTT      time.Duration
	smoothedRTT time.Duration
	latestRTT   time.Duration
}

func (f *fakeRTTStats) MinRTT() time.Duration                       { return f.minRTT }
func (f *fakeRTTStats) LatestRTT() time.Duration                    { return f.latestRTT }
func (f *fakeRTTStats) SmoothedRTT() time.Duration                  { return f.smoothedRTT }
func (f *fakeRTTStats) MeanDeviation() time.Duration                { return 0 }
func (f *fakeRTTStats) MaxAckDelay() time.Duration                  { return 0 }
func (f *fakeRTTStats) PTO(includeMaxAckDelay bool) time.Duration   { return f.smoothedRTT }
func (f *fakeRTTStats) UpdateRTT(sendDelta, ackDelay time.Duration) {}
func (f *fakeRTTStats) SetMaxAckDelay(mad time.Duration)            {}
func (f *fakeRTTStats) SetInitialRTT(t time.Duration)               {}

const testMSS = congestion.ByteCount(1252)

// driveStartup 用「贴近 apernet 真实驱动方式」喂 bbr2：
//   - 发包时间在一个 RTT 内按带宽铺开（不是一瞬间全发）
//   - ack 一个 RTT 后逐包按到达时间回来（不是一批同一时刻）
//
// 返回若干轮后的 cwnd（字节）。bottleneckBps 为链路瓶颈带宽。
func driveStartup(t *testing.T, rounds int, rtt time.Duration, bottleneckBps uint64) congestion.ByteCount {
	s := NewBBR2Sender(DefaultClock{}, testMSS, 0, false)
	s.SetRTTStatsProvider(&fakeRTTStats{minRTT: rtt, smoothedRTT: rtt, latestRTT: rtt})

	now := monotime.Time(time.Now().UnixNano())
	var pn congestion.PacketNumber
	var bytesInFlight congestion.ByteCount

	// 瓶颈：每字节占用的时间
	nsPerByte := float64(time.Second) / float64(bottleneckBps)

	type inflightPkt struct {
		pn       congestion.PacketNumber
		size     congestion.ByteCount
		ackAt    monotime.Time
	}
	var inflight []inflightPkt

	for round := 0; round < rounds; round++ {
		roundStart := now
		cwnd := s.GetCongestionWindow()

		// 在这一个 RTT 内，按瓶颈带宽把 cwnd 铺开发出去。
		var newSent []inflightPkt
		sendTime := roundStart
		for bytesInFlight+testMSS <= cwnd {
			pn++
			s.OnPacketSent(sendTime, bytesInFlight, pn, testMSS, true)
			bytesInFlight += testMSS
			// 该包一个 RTT 后到达对端再回 ack
			ackAt := sendTime.Add(rtt)
			newSent = append(newSent, inflightPkt{pn, testMSS, ackAt})
			// 下一包的发送时间按瓶颈带宽推进
			sendTime = sendTime.Add(time.Duration(nsPerByte * float64(testMSS)))
		}
		inflight = append(inflight, newSent...)

		// 推进到本轮所有包都 ack 完。逐包按 ackAt 顺序、各自时间回 ack
		// （模拟 apernet 一个 ACK 帧只确认到当时已到达的包）。
		for _, p := range inflight {
			now = p.ackAt
			acked := []congestion.AckedPacketInfo{{
				PacketNumber: p.pn,
				BytesAcked:   p.size,
				ReceivedTime: now,
			}}
			priorInFlight := bytesInFlight
			s.OnCongestionEventEx(priorInFlight, now, acked, nil)
			bytesInFlight -= p.size
		}
		inflight = inflight[:0]

		t.Logf("round %2d: cwnd=%d bytes (%d pkts) mode=%v bw=%d",
			round, s.GetCongestionWindow(), s.GetCongestionWindow()/testMSS,
			s.mode, s.BandwidthEstimate())
	}
	return s.GetCongestionWindow()
}

// driveStartupCwndLimited 用「贴近 apernet 真实驱动」的方式喂 cwnd 受限的下载场景：
//   - 每轮按瓶颈带宽把 cwnd 铺开发包（pacing，发送时间各不相同）
//   - 一个 RTT 后，按真实接收端节奏把到达的包打成 ACK 帧（batch，每帧含多包、共享 rcvTime）回传，
//     而不是「每个包单独一次 OnCongestionEventEx」。
//
// 关键：apernet 的 ackhandler 把一个 ACK 帧里的所有确认包打成一个 batch、一次性调
// OnCongestionEventEx（见 apernet quic-go sent_packet_handler.go 的 ackedPacketsInfo 循环）。
// 用「每包一帧」驱动会让 BBR 的 ack-rate 参考点(a0)退化成一个完整 RTT 前，使带宽被低估成
// cwnd/RTT，从而误判为「STARTUP 不增长」。本驱动改成 batch，复现真实链路的指数增长。
func driveStartupCwndLimited(t *testing.T, rounds int, rtt time.Duration, bottleneckBps uint64) congestion.ByteCount {
	s := NewBBR2Sender(DefaultClock{}, testMSS, 0, false)
	s.SetRTTStatsProvider(&fakeRTTStats{minRTT: rtt, smoothedRTT: rtt, latestRTT: rtt})

	now := monotime.Time(time.Now().UnixNano())
	var pn congestion.PacketNumber
	var bytesInFlight congestion.ByteCount
	nsPerByte := float64(time.Second) / float64(bottleneckBps)
	const acksPerFrame = 8 // 一个 ACK 帧确认的包数(接收端聚合)

	type rec struct {
		pn    congestion.PacketNumber
		size  congestion.ByteCount
		ackAt monotime.Time
	}

	for round := 0; round < rounds; round++ {
		cwnd := s.GetCongestionWindow()
		var sent []rec
		sendTime := now
		// 按瓶颈带宽铺开发包(pacing)，发送时间各不相同。
		for bytesInFlight+testMSS <= cwnd {
			pn++
			s.OnPacketSent(sendTime, bytesInFlight, pn, testMSS, true)
			bytesInFlight += testMSS
			sent = append(sent, rec{pn, testMSS, sendTime.Add(rtt)})
			sendTime = sendTime.Add(time.Duration(nsPerByte * float64(testMSS)))
		}
		// 按到达顺序，把包打成 acksPerFrame 个一帧的 ACK(batch)回传，shared rcvTime=该帧最后一包到达时间。
		for i := 0; i < len(sent); i += acksPerFrame {
			end := i + acksPerFrame
			if end > len(sent) {
				end = len(sent)
			}
			frame := sent[i:end]
			ackTime := frame[len(frame)-1].ackAt
			acked := make([]congestion.AckedPacketInfo, 0, len(frame))
			for _, r := range frame {
				acked = append(acked, congestion.AckedPacketInfo{
					PacketNumber: r.pn, BytesAcked: r.size, ReceivedTime: ackTime,
				})
			}
			s.OnCongestionEventEx(bytesInFlight, ackTime, acked, nil)
			bytesInFlight -= testMSS * congestion.ByteCount(len(frame))
		}
		now = sent[len(sent)-1].ackAt
		t.Logf("round %2d: cwnd=%d (%d pkts) mode=%v bw=%d sent=%d",
			round, s.GetCongestionWindow(), s.GetCongestionWindow()/testMSS, s.mode,
			s.BandwidthEstimate(), len(sent))
	}
	return s.GetCongestionWindow()
}

// TestReproCwndLimited 在 cwnd 受限场景下断言 STARTUP 指数增长(逼近 BDP 而非卡在初始窗口附近)。
// BDP = 50Mbps × 180ms / 8 ≈ 1.125MB ≈ 900 个 1252B 包。
func TestReproCwndLimited(t *testing.T) {
	rtt := 180 * time.Millisecond
	bottleneck := uint64(50 * 1000 * 1000 / 8)
	s := NewBBR2Sender(DefaultClock{}, testMSS, 0, false)
	initial := s.GetCongestionWindow()
	final := driveStartupCwndLimited(t, 10, rtt, bottleneck)
	t.Logf("initial=%d final=%d ratio=%.1f", initial, final, float64(final)/float64(initial))
	if final <= initial*8 {
		t.Fatalf("STARTUP 未指数增长：initial=%d final=%d", initial, final)
	}
	// STARTUP 应逼近 BDP(~900 包)，而非卡在 ~50 包的低估区间。
	bdp := congestion.ByteCount(bottleneck) * congestion.ByteCount(rtt) / congestion.ByteCount(time.Second)
	if final < bdp/2 {
		t.Fatalf("STARTUP cwnd 未逼近 BDP：final=%d (%d 包) BDP=%d (%d 包)",
			final, final/testMSS, bdp, bdp/testMSS)
	}
}

// TestReproStartupGrowth 复现：真实驱动方式下，STARTUP 阶段 cwnd 应随无损 ack 显著增长。
func TestReproStartupGrowth(t *testing.T) {
	rtt := 180 * time.Millisecond
	bottleneck := uint64(50 * 1000 * 1000 / 8) // 50 Mbps -> bytes/s

	s := NewBBR2Sender(DefaultClock{}, testMSS, 0, false)
	initialCwnd := s.GetCongestionWindow()

	finalCwnd := driveStartup(t, 12, rtt, bottleneck)

	t.Logf("initial cwnd=%d final cwnd=%d", initialCwnd, finalCwnd)
	if finalCwnd <= initialCwnd*4 {
		t.Fatalf("cwnd 未显著增长：initial=%d final=%d（STARTUP 期望近似每 RTT 翻倍）",
			initialCwnd, finalCwnd)
	}
}
