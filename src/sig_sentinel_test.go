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

// APN 诊断里那句 operator.numeric 没服务时是 ","，得从 APN 行反推。
func TestPLMNFromRow(t *testing.T) {
	row := "Row: 0 _id=4058, name=5gnet-pro, numeric=46006, mcc=460, mnc=06, apn=5gnet-pro"
	if got := plmnFromRow(row); got != "46006" {
		t.Fatalf("numeric 优先，得到 %q", got)
	}
	// 只有 mcc/mnc 的模板行：mnc 单数字，要补前导零
	row2 := "Row: 1 _id=7, name=CMWAP, mcc=460, mnc=1, apn=cmwap"
	if got := plmnFromRow(row2); got != "46001" {
		t.Fatalf("mcc+mnc 补齐，得到 %q", got)
	}
	if got := plmnFromRow("No result found."); got != "" {
		t.Fatalf("空行不该猜出编码，得到 %q", got)
	}
	if plmnOK(",") || plmnOK("") || plmnOK("4600") || plmnOK("4600612") {
		t.Fatal("plmnOK 放过了非法值")
	}
	if !plmnOK("46006") || !plmnOK("460061") {
		t.Fatal("plmnOK 拒了合法值")
	}
}
