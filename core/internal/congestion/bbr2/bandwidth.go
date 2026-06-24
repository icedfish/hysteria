// BBRv2 bandwidth type definitions
// src from: https://github.com/cloudflare/quiche

package bbr2

import (
	"math"
	"math/bits"
	"time"

	"github.com/apernet/quic-go/congestion"
)

// numNanosPerSecond 与 quiche bandwidth.rs 的 NUM_NANOS_PER_SECOND 对齐。
const numNanosPerSecond = uint64(time.Second / time.Nanosecond)

// Bandwidth represents a data rate in bits per second.
type Bandwidth uint64

const (
	BitsPerSecond   Bandwidth = 1
	BytesPerSecond  Bandwidth = 8 * BitsPerSecond
	KBitsPerSecond  Bandwidth = 1000 * BitsPerSecond
	KBytesPerSecond Bandwidth = 8 * KBitsPerSecond
	MBitsPerSecond  Bandwidth = 1000 * KBitsPerSecond
	MBytesPerSecond Bandwidth = 8 * MBitsPerSecond
	GBitsPerSecond  Bandwidth = 1000 * MBitsPerSecond
	GBytesPerSecond Bandwidth = 8 * GBitsPerSecond

	infBandwidth Bandwidth = math.MaxUint64
)

// BandwidthFromBytesAndTimeDelta creates a Bandwidth from bytes and time delta.
// 与 quiche Bandwidth::from_bytes_and_time_delta 逐位对齐：先乘后除(8*bytes*1e9 / nanos)，
// 避免「先整除再乘 8」的截断误差；零字节返回 0，结果不足 1 bit/s 时下取整为 1。
func BandwidthFromBytesAndTimeDelta(bytes congestion.ByteCount, delta time.Duration) Bandwidth {
	if bytes == 0 {
		return 0
	}

	nanos := uint64(delta)
	if delta <= 0 {
		// quiche 用 Duration(无符号)，nanos==0 时置 1；负值在此等价处理。
		nanos = 1
	}

	// num_nano_bits = 8 * bytes * NUM_NANOS_PER_SECOND，可能溢出 u64，用 128 位中间值。
	hi, lo := bits.Mul64(8*uint64(bytes), numNanosPerSecond)
	if hi == 0 {
		numNanoBits := lo
		if numNanoBits < nanos {
			return Bandwidth(1)
		}
		return Bandwidth(numNanoBits / nanos)
	}
	// 128 位 / 64 位（hi < nanos 时商落在 64 位内；否则带宽极大，饱和）。
	if hi >= nanos {
		return infBandwidth
	}
	q, _ := bits.Div64(hi, lo, nanos)
	return Bandwidth(q)
}

// BandwidthFromBytesPerSecond creates a Bandwidth from bytes per second.
func BandwidthFromBytesPerSecond(bytesPerSecond uint64) Bandwidth {
	return Bandwidth(bytesPerSecond * uint64(BytesPerSecond))
}

// ToBytesPerSecond converts bandwidth to bytes per second.
func (b Bandwidth) ToBytesPerSecond() uint64 {
	return uint64(b) / uint64(BytesPerSecond)
}

// ToBytesPerPeriod returns the number of bytes that can be transmitted in the given period.
// 与 quiche Bandwidth::to_bytes_per_period 逐位对齐：bits_per_second * nanos / (8*1e9)，
// 先乘后除避免截断；用 128 位中间值防溢出并在越界时饱和到 u64 上限。
func (b Bandwidth) ToBytesPerPeriod(period time.Duration) congestion.ByteCount {
	if b == infBandwidth {
		if period != 0 {
			return congestion.ByteCount(math.MaxInt64)
		}
		return 0
	}
	if period <= 0 {
		return 0
	}

	nanos := uint64(period)
	divisor := uint64(BytesPerSecond) * numNanosPerSecond // 8 * 1e9

	hi, lo := bits.Mul64(uint64(b), nanos)
	if hi == 0 {
		return congestion.ByteCount(lo / divisor)
	}
	if hi >= divisor {
		// 商会超出 u64，饱和。
		return congestion.ByteCount(math.MaxInt64)
	}
	q, _ := bits.Div64(hi, lo, divisor)
	return congestion.ByteCount(q)
}

// Mul multiplies bandwidth by a float64 factor.
func (b Bandwidth) Mul(factor float64) Bandwidth {
	return Bandwidth(float64(b) * factor)
}

// IsZero returns true if bandwidth is zero.
func (b Bandwidth) IsZero() bool {
	return b == 0
}

// IsInfinite returns true if bandwidth is infinite.
func (b Bandwidth) IsInfinite() bool {
	return b == infBandwidth
}

// BytesFromBandwidthAndTimeDelta calculates bytes from bandwidth and time delta.
func BytesFromBandwidthAndTimeDelta(bandwidth Bandwidth, delta time.Duration) congestion.ByteCount {
	return bandwidth.ToBytesPerPeriod(delta)
}
