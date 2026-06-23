package cmd

import "testing"

// 覆盖本 fork 新增的 bbr2 拥塞控制类型在配置解析层被正确接受。
func TestNormalizeCongestionType_BBR2(t *testing.T) {
	cases := map[string]string{
		"bbr2": "bbr2",
		"BBR2": "bbr2", // 大小写不敏感
		"bbr":  "bbr",
		"":     "bbr", // 默认
		"reno": "reno",
	}
	for in, want := range cases {
		got, err := normalizeCongestionType(in)
		if err != nil {
			t.Fatalf("normalizeCongestionType(%q) 意外报错: %v", in, err)
		}
		if got != want {
			t.Errorf("normalizeCongestionType(%q) = %q, 期望 %q", in, got, want)
		}
	}
	if _, err := normalizeCongestionType("foobar"); err == nil {
		t.Errorf("normalizeCongestionType(\"foobar\") 应报不支持的类型，但没有")
	}
}
