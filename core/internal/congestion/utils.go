package congestion

import (
	"fmt"
	"strings"

	"github.com/apernet/hysteria/core/v2/internal/congestion/bbr"
	"github.com/apernet/hysteria/core/v2/internal/congestion/bbr2"
	"github.com/apernet/hysteria/core/v2/internal/congestion/brutal"
	"github.com/apernet/quic-go"
)

const (
	TypeBBR  = "bbr"
	TypeBBR2 = "bbr2"
	TypeReno = "reno"
)

func NormalizeType(congestionType string) (string, error) {
	switch normalized := strings.ToLower(congestionType); normalized {
	case "", TypeBBR:
		return TypeBBR, nil
	case TypeBBR2:
		return TypeBBR2, nil
	case TypeReno:
		return TypeReno, nil
	default:
		return "", fmt.Errorf("unsupported congestion type %q", congestionType)
	}
}

func NormalizeBBRProfile(profile string) (string, error) {
	normalized, err := bbr.ParseProfile(profile)
	if err != nil {
		return "", err
	}
	return string(normalized), nil
}

func UseBBR(conn *quic.Conn, profile bbr.Profile) {
	conn.SetCongestionControl(bbr.NewBbrSender(
		bbr.DefaultClock{},
		bbr.GetInitialPacketSize(conn.RemoteAddr()),
		profile,
	))
}

// UseBBR2 注入正统 BBRv2（移植自 SagerNet/sing-quic congestion_bbr2，算法源 cloudflare/quiche）。
// 相比 hysteria 内置的 BBR1.5，BBR2 在高随机丢包链路上不会狠退避——这是跨境腿取代 Brutal 的关键诉求。
// bbr2 只有二元 aggressive 档；沿用 hysteria 三档 profile 配置，将 aggressive 映射为 true、其余为 false。
// initialCongestionWindow 传 0 → 包内默认 10×MSS。
func UseBBR2(conn *quic.Conn, aggressive bool) {
	conn.SetCongestionControl(bbr2.NewBBR2Sender(
		bbr2.DefaultClock{},
		bbr.GetInitialPacketSize(conn.RemoteAddr()),
		0,
		aggressive,
	))
}

func UseBrutal(conn *quic.Conn, tx uint64) {
	conn.SetCongestionControl(brutal.NewBrutalSender(tx))
}

func UseConfigured(conn *quic.Conn, congestionType, bbrProfile string) {
	switch congestionType {
	case TypeReno:
		return
	case TypeBBR2:
		UseBBR2(conn, bbrProfile == string(bbr.ProfileAggressive))
	default:
		UseBBR(conn, bbr.Profile(bbrProfile))
	}
}
