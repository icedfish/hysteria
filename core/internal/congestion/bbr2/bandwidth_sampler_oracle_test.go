package bbr2

import (
	"testing"
	"time"

	"github.com/apernet/quic-go/congestion"
	"github.com/apernet/quic-go/monotime"
)

// 本文件把 cloudflare/quiche gcongestion/bbr/bandwidth_sampler.rs 的核心单元测试
// 移植成 Go，用 quiche 原版断言的「精确带宽值」当 oracle 校验我们的 BandwidthSampler 翻译是否正确。
// 来源: https://github.com/cloudflare/quiche/blob/master/quiche/src/recovery/gcongestion/bbr/bandwidth_sampler.rs
// 测试矩阵覆盖 overestimateAvoidance × chooseA0PointFix 四种组合(与 Rust rstest 一致)。

const oracleRegularPacketSize = congestion.ByteCount(1280)

// bwFromBytesPerSecond 对应 Rust Bandwidth::from_bytes_per_second。
func bwFromBytesPerSecond(bps uint64) Bandwidth {
	return Bandwidth(bps * 8)
}

// bwFromKbitsPerSecond 对应 Rust Bandwidth::from_kbits_per_second。
func bwFromKbitsPerSecond(kbits uint64) Bandwidth {
	return Bandwidth(kbits * 1000)
}

// oracleTestSender 对应 Rust 测试里的 TestSender，逐包驱动 BandwidthSampler。
type oracleTestSender struct {
	t                      *testing.T
	sampler                *BandwidthSampler
	samplerAppLimitedStart bool
	bytesInFlight          congestion.ByteCount
	clock                  monotime.Time
	maxBandwidth           Bandwidth
	estUpperBound          Bandwidth
	roundTripCount         RoundTripCount
	// 记录每个已发送但未确认包的 size/sentTime(替代 Rust 里 peek connection_state_map)。
	sentSize map[congestion.PacketNumber]congestion.ByteCount
	sentTime map[congestion.PacketNumber]monotime.Time
}

func newOracleTestSender(overestimateAvoidance, chooseA0PointFix bool) *oracleTestSender {
	s := NewBandwidthSampler(0, overestimateAvoidance, chooseA0PointFix)
	return &oracleTestSender{
		sampler:                s,
		samplerAppLimitedStart: s.IsAppLimited(),
		clock:                  monotime.Time(time.Now().UnixNano()),
		maxBandwidth:           0,
		estUpperBound:          infBandwidth,
		sentSize:               make(map[congestion.PacketNumber]congestion.ByteCount),
		sentTime:               make(map[congestion.PacketNumber]monotime.Time),
	}
}

func (ts *oracleTestSender) sendPacket(pn congestion.PacketNumber, sz congestion.ByteCount, retransmittable bool) {
	ts.sampler.OnPacketSent(ts.clock, pn, sz, ts.bytesInFlight, retransmittable)
	if retransmittable {
		ts.bytesInFlight += sz
	}
	ts.sentSize[pn] = sz
	ts.sentTime[pn] = ts.clock
}

func (ts *oracleTestSender) advanceTime(d time.Duration) {
	ts.clock = ts.clock.Add(d)
}

// ackPacket 确认单个包，返回该 ack 事件的 max bandwidth 样本。
func (ts *oracleTestSender) ackPacket(pn congestion.PacketNumber) bandwidthSample {
	sz := ts.sentSize[pn]
	ts.bytesInFlight -= sz

	sample := ts.sampler.OnCongestionEvent(
		ts.clock,
		[]congestion.AckedPacketInfo{{PacketNumber: pn, BytesAcked: sz, ReceivedTime: ts.clock}},
		nil,
		ts.maxBandwidth,
		ts.estUpperBound,
		ts.roundTripCount,
	)
	if sample.SampleMaxBandwidth > ts.maxBandwidth {
		ts.maxBandwidth = sample.SampleMaxBandwidth
	}
	return bandwidthSample{
		bandwidth:   sample.SampleMaxBandwidth,
		rtt:         sample.SampleRtt,
		stateAtSend: sample.LastPacketSendState,
	}
}

func (ts *oracleTestSender) losePacket(pn congestion.PacketNumber) SendTimeState {
	sz := ts.sentSize[pn]
	ts.bytesInFlight -= sz
	sample := ts.sampler.OnCongestionEvent(
		ts.clock,
		nil,
		[]congestion.LostPacketInfo{{PacketNumber: pn, BytesLost: sz}},
		ts.maxBandwidth,
		ts.estUpperBound,
		ts.roundTripCount,
	)
	return sample.LastPacketSendState
}

func (ts *oracleTestSender) send40AndAckFirst20(timeBetween time.Duration) {
	for i := congestion.PacketNumber(1); i <= 20; i++ {
		ts.sendPacket(i, oracleRegularPacketSize, true)
		ts.advanceTime(timeBetween)
	}
	for i := congestion.PacketNumber(1); i <= 20; i++ {
		ts.ackPacket(i)
		ts.sendPacket(i+20, oracleRegularPacketSize, true)
		ts.advanceTime(timeBetween)
	}
}

func forEachOracleCombo(t *testing.T, fn func(t *testing.T, overestimateAvoidance, chooseA0PointFix bool)) {
	combos := []struct {
		oa, a0 bool
	}{{false, false}, {false, true}, {true, false}, {true, true}}
	for _, c := range combos {
		c := c
		name := ""
		if c.oa {
			name += "OA1"
		} else {
			name += "OA0"
		}
		if c.a0 {
			name += "_A0fix1"
		} else {
			name += "_A0fix0"
		}
		t.Run(name, func(t *testing.T) {
			fn(t, c.oa, c.a0)
		})
	}
}

// TestOracleSendAndWait 对应 Rust send_and_wait：恒定带宽下每个样本必须等于精确期望值。
func TestOracleSendAndWait(t *testing.T) {
	forEachOracleCombo(t, func(t *testing.T, oa, a0 bool) {
		ts := newOracleTestSender(oa, a0)
		timeBetween := 10 * time.Millisecond
		expected := bwFromBytesPerSecond(uint64(oracleRegularPacketSize) * 100)

		for i := congestion.PacketNumber(1); i < 20; i++ {
			ts.sendPacket(i, oracleRegularPacketSize, true)
			ts.advanceTime(timeBetween)
			got := ts.ackPacket(i).bandwidth
			if got != expected {
				t.Fatalf("pkt %d: bw=%d want %d", i, got, expected)
			}
		}

		for i := congestion.PacketNumber(20); i < 25; i++ {
			timeBetween *= 2
			expected = expected.Mul(0.5)
			ts.sendPacket(i, oracleRegularPacketSize, true)
			ts.advanceTime(timeBetween)
			got := ts.ackPacket(i).bandwidth
			if got != expected {
				t.Fatalf("pkt %d: bw=%d want %d", i, got, expected)
			}
		}
	})
}

// TestOracleSendPaced 对应 Rust send_paced：固定 cwnd=20 的窗口发送，21-40 必须等于精确期望带宽。
func TestOracleSendPaced(t *testing.T) {
	forEachOracleCombo(t, func(t *testing.T, oa, a0 bool) {
		ts := newOracleTestSender(oa, a0)
		timeBetween := 1 * time.Millisecond
		expected := bwFromKbitsPerSecond(uint64(oracleRegularPacketSize) * 8)

		ts.send40AndAckFirst20(timeBetween)
		for i := congestion.PacketNumber(21); i <= 40; i++ {
			got := ts.ackPacket(i).bandwidth
			if got != expected {
				t.Fatalf("pkt %d: bw=%d want %d", i, got, expected)
			}
			ts.advanceTime(timeBetween)
		}
	})
}

// TestOracleCompressedAck 对应 Rust compressed_ack：ack 突发到达时，最终样本仍须等于真实发送带宽。
func TestOracleCompressedAck(t *testing.T) {
	forEachOracleCombo(t, func(t *testing.T, oa, a0 bool) {
		ts := newOracleTestSender(oa, a0)
		timeBetween := 1 * time.Millisecond
		expected := bwFromKbitsPerSecond(uint64(oracleRegularPacketSize) * 8)

		ts.send40AndAckFirst20(timeBetween)
		ts.advanceTime(timeBetween * 15)

		small := 20 * time.Microsecond
		var last Bandwidth
		for i := congestion.PacketNumber(21); i <= 40; i++ {
			last = ts.ackPacket(i).bandwidth
			ts.advanceTime(small)
		}
		if last != expected {
			t.Fatalf("last bw=%d want %d", last, expected)
		}
	})
}

// TestOracleReorderedAck 对应 Rust reordered_ack：乱序确认下样本仍须等于精确期望带宽。
func TestOracleReorderedAck(t *testing.T) {
	forEachOracleCombo(t, func(t *testing.T, oa, a0 bool) {
		ts := newOracleTestSender(oa, a0)
		timeBetween := 1 * time.Millisecond
		expected := bwFromKbitsPerSecond(uint64(oracleRegularPacketSize) * 8)

		ts.send40AndAckFirst20(timeBetween)
		for i := congestion.PacketNumber(0); i < 20; i++ {
			got := ts.ackPacket(40 - i).bandwidth
			if got != expected {
				t.Fatalf("reverse pkt %d: bw=%d want %d", 40-i, got, expected)
			}
			ts.sendPacket(41+i, oracleRegularPacketSize, true)
			ts.advanceTime(timeBetween)
		}
		for i := congestion.PacketNumber(41); i <= 60; i++ {
			got := ts.ackPacket(i).bandwidth
			if got != expected {
				t.Fatalf("pkt %d: bw=%d want %d", i, got, expected)
			}
			ts.advanceTime(timeBetween)
		}
	})
}

// TestOracleFirstRoundTrip 对应 Rust first_round_trip：第一轮样本应单调递增，
// 最终样本逼近真实带宽(<real 且 >0.9*real)。这是直接针对「STARTUP 首轮不应严重低估」的回归。
func TestOracleFirstRoundTrip(t *testing.T) {
	forEachOracleCombo(t, func(t *testing.T, oa, a0 bool) {
		ts := newOracleTestSender(oa, a0)
		timeBetween := 1 * time.Millisecond
		rtt := 800 * time.Millisecond
		numPackets := congestion.PacketNumber(10)
		numBytes := oracleRegularPacketSize * congestion.ByteCount(numPackets)
		realBw := BandwidthFromBytesAndTimeDelta(numBytes, rtt)

		for i := congestion.PacketNumber(1); i <= 10; i++ {
			ts.sendPacket(i, oracleRegularPacketSize, true)
			ts.advanceTime(timeBetween)
		}
		ts.advanceTime(rtt - timeBetween*time.Duration(numPackets))

		var last Bandwidth
		for i := congestion.PacketNumber(1); i <= 10; i++ {
			sample := ts.ackPacket(i).bandwidth
			if sample <= last {
				t.Fatalf("pkt %d: sample %d not increasing over %d", i, sample, last)
			}
			last = sample
			ts.advanceTime(timeBetween)
		}
		if !(last < realBw) {
			t.Fatalf("last sample %d should be < realBw %d", last, realBw)
		}
		if !(last > realBw.Mul(0.9)) {
			t.Fatalf("last sample %d should be > 0.9*realBw %d", last, realBw.Mul(0.9))
		}
	})
}

// TestOracleSendWithLosses 对应 Rust send_with_losses：50% 丢包下，被确认包的带宽样本须等于精确半速期望。
func TestOracleSendWithLosses(t *testing.T) {
	forEachOracleCombo(t, func(t *testing.T, oa, a0 bool) {
		ts := newOracleTestSender(oa, a0)
		timeBetween := 1 * time.Millisecond
		expected := bwFromKbitsPerSecond(uint64(oracleRegularPacketSize) / 2 * 8)

		for i := congestion.PacketNumber(1); i <= 20; i++ {
			ts.sendPacket(i, oracleRegularPacketSize, true)
			ts.advanceTime(timeBetween)
		}
		for i := congestion.PacketNumber(1); i <= 20; i++ {
			if i%2 == 0 {
				ts.ackPacket(i)
			} else {
				ts.losePacket(i)
			}
			ts.sendPacket(i+20, oracleRegularPacketSize, true)
			ts.advanceTime(timeBetween)
		}
		for i := congestion.PacketNumber(21); i <= 40; i++ {
			if i%2 == 0 {
				got := ts.ackPacket(i).bandwidth
				if got != expected {
					t.Fatalf("pkt %d: bw=%d want %d", i, got, expected)
				}
			} else {
				ts.losePacket(i)
			}
			ts.advanceTime(timeBetween)
		}
	})
}
