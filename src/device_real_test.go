package main

// 本文件的数据全部来自真机抓取（OnePlus 8T / KB2000 / Android 11 / APatch），
// 不是人造样本。每一条都对应一个线上踩到的坑，改动解析时先看这里的断言。

import (
	"testing"
)

// 真机 df -k /data：Mounted on 一列是 /system/etc/hosts（overlay/B 分区设备常见），
// 旧实现按 "/data" 匹配，结果总量、用量、百分比全是 null。
const realDfData = `Filesystem      1K-blocks      Used Available Use% Mounted on
/dev/block/dm-9 235358060 165887232  69470828  71% /system/etc/hosts
`

func TestParseStorageRealDeviceMountPoint(t *testing.T) {
	st := parseStorage(realDfData)
	if st.TotalGB == nil || st.UsedGB == nil || st.Percent == nil {
		t.Fatalf("df 解析为空：total=%v used=%v pct=%v", st.TotalGB, st.UsedGB, st.Percent)
	}
	if *st.TotalGB < 200 || *st.TotalGB > 260 {
		t.Fatalf("总量不对：%.1f GB（期望 224.5 左右）", *st.TotalGB)
	}
	if *st.UsedGB < 140 || *st.UsedGB > 180 {
		t.Fatalf("已用不对：%.1f GB（期望 158.2 左右）", *st.UsedGB)
	}
	if *st.Percent != 71 {
		t.Fatalf("百分比不对：%d（期望 71）", *st.Percent)
	}
}

// 真机 df 的老格式（Mounted on 就是 /data）必须继续可用，别为了新 ROM 弄坏旧的。
const realDfLegacy = `Filesystem      1K-blocks      Used Available Use% Mounted on
/dev/block/dm-2  104857600  52428800  52428800  50% /data
`

func TestParseStorageLegacyLayout(t *testing.T) {
	st := parseStorage(realDfLegacy)
	if st.TotalGB == nil || *st.TotalGB != 100 {
		t.Fatalf("老格式总量应为 100 GB，得到 %v", st.TotalGB)
	}
	if st.Percent == nil || *st.Percent != 50 {
		t.Fatalf("老格式百分比应为 50，得到 %v", st.Percent)
	}
}

// 真机 thermal zone 全量。里面混着三类不是温度的东西：
// vbat/ibat/bcl（电压、电流、电量档位）、soc（电量百分比）、负数的绝对零度占位。
// 旧实现取到 pm8150b-vbat-lvl0:3836，按温度除 10 得到 383.6℃。
const realThermalZones = `aoss0-usr:35800
cpu-0-0-usr:36600
pm8150_tz:37944
pm8150b_tz:37295
pm8150b-ibat-lvl0:-78
pm8150b-vbat-lvl0:3836
pm8150b-vbat-lvl1:3836
pm8150b-bcl-lvl0:0
soc:74
pm8150l_tz:39825
pm8150l-bcl-lvl0:-274000
conn-therm-usr:25283
skin-therm-usr:35649
mmw-pa1-usr:-40000
mmw-pa2-usr:35618
battery:34800
shell_front:34072
`

func TestParseThermalRealZones(t *testing.T) {
	th := parseThermal(realThermalZones)
	if th.Max == nil {
		t.Fatal("温度解析为空")
	}
	if *th.Max < 39 || *th.Max > 40 {
		t.Fatalf("最高温应为 39.8℃ 左右，得到 %.1f（zone %s）", *th.Max, th.Hottest)
	}
	if th.Hottest != "pm8150l_tz" {
		t.Fatalf("最高温 zone 应为 pm8150l_tz，得到 %s", th.Hottest)
	}
	for _, z := range th.Zones {
		if z.Temp < 0 || z.Temp > 120 {
			t.Fatalf("zone %s 的 %.1f℃ 不合理，应被过滤", z.Zone, z.Temp)
		}
		switch z.Zone {
		case "soc", "pm8150b-vbat-lvl0", "pm8150b-vbat-lvl1", "pm8150b-bcl-lvl0", "pm8150l-bcl-lvl0":
			t.Fatalf("非温度 zone %s 不该进列表", z.Zone)
		}
	}
}

// 真机三卡机的 getprop：每张卡的值用逗号拼在一行，空槽就只剩逗号。
const (
	realOperatorAlpha = "CHN-UNICOM,"
	realNetworkType   = "LTE,Unknown"
	realSimState      = "LOADED,NOT_READY"
)

func TestFirstPropRealMultiSim(t *testing.T) {
	cases := []struct{ in, want string }{
		{realOperatorAlpha, "CHN-UNICOM"},
		{realNetworkType, "LTE"},
		{realSimState, "LOADED"},
		{"CHN-UNICOM,,", "CHN-UNICOM"},
		{"[CHN-UNICOM,]", "CHN-UNICOM"},
		{"", ""},
		{" , , ", ""},
		{"CMCC", "CMCC"},
	}
	for _, c := range cases {
		if got := firstProp(c.in); got != c.want {
			t.Fatalf("firstProp(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}
