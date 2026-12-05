package main

import "testing"

func TestCleanMultiSim(t *testing.T) {
	cases := map[string]string{
		"LTE,Unknown":    "LTE",
		"CHN-UNICOM,":    "CHN-UNICOM",
		"NR,LTE,Unknown": "NR,LTE",
		"LTE,LTE":        "LTE",
		"":               "",
	}
	for in, want := range cases {
		if got := cleanMultiSim(in); got != want {
			t.Errorf("cleanMultiSim(%q)=%q want %q", in, got, want)
		}
	}
}
