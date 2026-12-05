package main

import "testing"

func TestSignalSentinel(t *testing.T) {
	// 一加 8T 在没服务时 dumpsys 的真实一行：全是 Integer.MAX_VALUE
	line := `mSignalStrength=SignalStrength:{mCdma=CellSignalStrengthCdma: cdmaDbm=2147483647 level=0,` +
		`mLte=CellSignalStrengthLte: rssi=2147483647 rsrp=2147483647 rsrq=2147483647 rssnr=2147483647 level=0}`
	s := parseSignal(line + "\n")
	if s.Rsrp != -1 || s.Rsrq != -1 || s.Rssi != -1 || s.Sinr != -1 {
		t.Fatalf("哨兵值没被拦掉: rsrp=%d rsrq=%d rssi=%d sinr=%d", s.Rsrp, s.Rsrq, s.Rssi, s.Sinr)
	}
	if s.Level != 0 {
		t.Fatalf("level 应该是 0，实际 %d", s.Level)
	}
}

func TestFirstPropSkipsUnknown(t *testing.T) {
	// gsm.network.type 在断服务时给 "Unknown"（首字母大写），原来大小写敏感漏掉
	if got := firstProp("[Unknown]"); got != "" {
		t.Fatalf("Unknown 应被丢掉，实际 %q", got)
	}
	if got := firstProp("[LTE,Unknown]"); got != "LTE" {
		t.Fatalf("应取 LTE，实际 %q", got)
	}
}

func TestSanitizeDbm(t *testing.T) {
	cases := map[int]int{-70: -70, 0: -1, 2147483647: -1, -1: -1}
	for in, want := range cases {
		if got := sanitizeDbm(in); got != want {
			t.Fatalf("sanitizeDbm(%d)=%d，期望 %d", in, got, want)
		}
	}
}
