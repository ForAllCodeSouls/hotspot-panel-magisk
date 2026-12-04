package main

import (
	"strings"
	"testing"
)

// 下面两段都是真机实测原文（一加 8T / ColorOS / Android 11），
// 直接把现场格式钉成回归用例，防止以后再按模拟器的格式瞎猜。

const realDumpsysSoftap = `
--Dump of SoftApManager--
mSoftApCountryCode: CN
mApConfig.SoftApConfiguration.SSID: lilikuaihuijia2
mApConfig.SoftApConfiguration.mBand: 1
mApConfig.SoftApConfiguration.hiddenSSID: false
mConnectedClients.size(): 2
mTimeoutEnabled: true
mCurrentSoftApInfo SoftApInfo{bandwidth= 2,frequency= 2462}
mStartTimestamp: 12-04 13:32:42.095
`

const realSoftapXML = `<?xml version='1.0' encoding='utf-8' standalone='yes' ?>
<WifiConfigStoreData>
<int name="Version" value="3" />
<SoftAp>
<string name="SSID">lilikuaihuijia2</string>
<int name="ApBand" value="1" />
<int name="Channel" value="0" />
<boolean name="HiddenSSID" value="false" />
<int name="SecurityType" value="1" />
<string name="Passphrase">xinxinlovelili</string>
<int name="MaxNumberOfClients" value="8" />
<boolean name="ClientControlByUser" value="false" />
<boolean name="AutoShutdownEnabled" value="true" />
<long name="ShutdownTimeoutMillis" value="300000" />
<BlockedClientList />
<AllowedClientList />
</SoftAp>
</WifiConfigStoreData>`

func TestParseSoftapRealDevice(t *testing.T) {
	d := parseSoftapDetail(realDumpsysSoftap)
	if d == nil {
		t.Fatal("真机逐行格式应该能解析")
	}
	if d.Source != "lines" {
		t.Errorf("source = %q", d.Source)
	}
	if d.SSID != "lilikuaihuijia2" {
		t.Errorf("SSID = %q", d.SSID)
	}
	if d.BandCode != 1 || d.Band != "2.4 GHz" {
		t.Errorf("band code=%d label=%q", d.BandCode, d.Band)
	}
	if d.Channel != 11 {
		t.Errorf("2462MHz 应换算成信道 11，实际 %d", d.Channel)
	}

	x := parseSoftapXML(realSoftapXML)
	if x == nil {
		t.Fatal("XML 应该能解析")
	}
	if x.Source != "xml" {
		t.Errorf("source = %q", x.Source)
	}
	if x.Pass != "xinxinlovelili" || !x.HasPass {
		t.Errorf("密码没读出来：%q hasPass=%v", x.Pass, x.HasPass)
	}
	if x.Security != "wpa2" {
		t.Errorf("SecurityType=1 应映射 wpa2，实际 %q", x.Security)
	}
	if x.MaxClients != 8 {
		t.Errorf("max clients = %d", x.MaxClients)
	}
	if !x.AutoShutdown || x.ShutdownSec != 300 {
		t.Errorf("自动关闭=%v 超时=%d", x.AutoShutdown, x.ShutdownSec)
	}
	if x.Fingerprint == "" {
		t.Error("应该算出密码指纹")
	}
}

func TestBuildAPNCopyArgs(t *testing.T) {
	row := &APNRow{
		APN: "5gnet", Name: "5gnet", Type: "default,supl",
		Protocol: "IPV4V6", RoamingProtocol: "IPV4V6",
	}
	got := strings.Join(buildAPNCopyArgs(row), " ")
	for _, want := range []string{
		"--bind apn:s:5gnet",
		"--bind type:s:default,supl",
		"--bind protocol:s:IPV4V6",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q，实际：%s", want, got)
		}
	}
	if strings.Contains(got, "password") || strings.Contains(got, "proxy") {
		t.Error("空字段不该拼进命令")
	}
}
