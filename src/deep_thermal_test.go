package main

import "testing"

// 真机（一加 8T / KB2000 / Android 11）从 /sys/class/thermal 读到的 64 个 zone，
// 原样贴在这里当 fixture。归并规则改坏时这条测试会立刻红。
var realZones = []ZoneTemp{
	{"cpu-1-2-step", 38.9, 0},
	{"cpu-1-5-step", 38.9, 0},
	{"cpu-1-6-step", 38.9, 0},
	{"cpu-1-5-usr", 38.5, 0},
	{"cpu-1-6-usr", 38.5, 0},
	{"cpu-1-1-step", 37.7, 0},
	{"cpu-0-0-usr", 37.4, 0},
	{"cpu-0-0-step", 37.4, 0},
	{"cpu-0-1-usr", 37.0, 0},
	{"cpu-0-2-usr", 37.0, 0},
	{"cpu-0-2-step", 37.0, 0},
	{"cpu-1-4-step", 37.0, 0},
	{"cpuss-0-usr", 37.0, 0},
	{"cpuss-1-usr", 37.0, 0},
	{"cpu-1-3-usr", 36.6, 0},
	{"cpu-1-4-usr", 36.6, 0},
	{"cpu-0-1-step", 36.6, 0},
	{"cpu-1-0-step", 36.6, 0},
	{"cpu-1-3-step", 36.6, 0},
	{"cpu-0-3-step", 36.2, 0},
	{"cpu-0-3-usr", 36.2, 0},
	{"cpu-1-7-step", 36.2, 0},
	{"cpu-1-7-usr", 35.8, 0},
	{"cpu-1-2-usr", 35.1, 0},
	{"cpu-1-0-usr", 0, 0},
	{"gpuss-1-usr", 33.7, 0},
	{"gpuss-max-step", 33.7, 0},
	{"gpuss-0-usr", 33.1, 0},
	{"skin-therm-usr", 35.4, 0},
	{"modem-skin-usr", 34.0, 0},
	{"apc-1-max-step", 38.9, 0},
	{"apc-0-max-step", 38.5, 0},
	{"modem-mmw1-mod-usr", 36.3, 0},
	{"modem-mmw2-mod-usr", 35.6, 0},
	{"modem-wifi-usr", 35.0, 0},
	{"conn-therm-usr", 34.7, 0},
	{"bms", 34.7, 0},
	{"aoss0-usr", 34.6, 0},
	{"pop-mem-step", 34.5, 0},
	{"ddr-step", 34.5, 0},
	{"q6-hvx-step", 34.5, 0},
	{"ddr-usr", 34.1, 0},
	{"q6-hvx-usr", 34.1, 0},
	{"modem-lte-sub6-pa1", 34.0, 0},
	{"modem-lte-sub6-pa2", 34.0, 0},
	{"modem-ambient-usr", 34.0, 0},
	{"xo-pmx55-usr", 34.0, 0},
	{"aoss-1-usr", 33.7, 0},
	{"cmpss-usr", 33.7, 0},
	{"video-step", 33.7, 0},
	{"cmpss-step", 33.7, 0},
	{"mmw-pa1-usr", 33.4, 0},
	{"shell_front", 33.4, 0},
	{"cwlan-usr", 33.3, 0},
	{"video-usr", 33.3, 0},
	{"camera-usr", 33.3, 0},
	{"npu-usr", 33.3, 0},
	{"cwlan-step", 33.3, 0},
	{"camera-step", 33.3, 0},
	{"modem-0-usr", 33.0, 0},
	{"modem-1-usr", 33.0, 0},
	{"npu-step", 32.9, 0},
	{"mmw-pa2-usr", 32.7, 0},
	{"pm8150l_tz", 0, 0},
}

func TestZoneGroupRealDevice(t *testing.T) {
	got := groupZones(realZones)

	if len(got) > 14 {
		t.Fatalf("归并后还有 %d 行，面板放不下；实际=%v", len(got), names(got))
	}
	want := map[string]float64{
		"CPU 0": 37.4,
		"CPU 1": 38.9,
		"GPU":   33.7,
		"电池":    34.7,
		"射频":    36.3,
		"机身":    35.4,
		"内存":    34.5,
	}
	seen := map[string]float64{}
	pos := map[string]int{}
	for i, z := range got {
		seen[z.Name] = z.Value
		pos[z.Name] = i
	}
	for k, v := range want {
		gv, ok := seen[k]
		if !ok {
			t.Errorf("缺少分组 %s，实际=%v", k, names(got))
			continue
		}
		if gv != v {
			t.Errorf("%s 应取组内最高温 %.1f，实际 %.1f", k, v, gv)
		}
	}
	for _, z := range got {
		if z.Value <= 0 {
			t.Errorf("分组 %s 的温度是 %.1f，没数据的传感器不该出现在列表里", z.Name, z.Value)
		}
	}
	// CPU 0 / CPU 1 必须排在 CPU 前面（单核集群信息量更小，靠后）
	if p0, ok0 := pos["CPU 0"]; ok0 {
		if pc, okc := pos["CPU"]; okc && p0 > pc {
			t.Errorf("CPU 0 应排在 CPU 之前，实际=%v", names(got))
		}
	}
}

func names(z []ZoneTemp) []string {
	out := make([]string, 0, len(z))
	for _, v := range z {
		out = append(out, v.Name)
	}
	return out
}

func TestZoneGroupAliases(t *testing.T) {
	cases := map[string]string{
		"cpu-0-0-usr":        "CPU 0",
		"cpu-1-4-step":       "CPU 1",
		"cpuss-1-usr":        "CPU 1",
		"apc-1-max-step":     "CPU",
		"gpuss-max-step":     "GPU",
		"bms":                "电池",
		"pm8150b-bcl-lvl1":   "电池",
		"conn-therm-usr":     "机身",
		"skin-therm-usr":     "机身",
		"modem-mmw1-mod-usr": "射频",
		"mmw-pa2-usr":        "射频",
		"pop-mem-step":       "内存",
		"cwlan-usr":          "WiFi",
		"aoss0-usr":          "SoC",
		"q6-hvx-step":        "SoC",
	}
	for in, want := range cases {
		if g := zoneGroup(in); g != want {
			t.Errorf("zoneGroup(%q) = %q，期望 %q", in, g, want)
		}
	}
}
