package main

// 用 ffmpeg 生成的 H.264 反验封装：写出来的 fMP4 必须能被 ffprobe 认成
// 一路正常视频（codec/尺寸/帧数都对）。没有 ffmpeg 的环境直接跳过，
// 不让本地跑测试变成硬依赖。

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestAnnexBSplit(t *testing.T) {
	p := newAnnexBParser()
	// 两段 NAL，第二段故意从中间截断（模拟网络分片）
	stream := []byte{
		0, 0, 0, 1, 0x67, 0x11, 0x22,
		0, 0, 0, 1, 0x68, 0x33,
		0, 0, 1, 0x65, 0x44, 0x55,
	}
	first := p.feed(stream[:8]) // 只到第二个 start code 中间
	for _, n := range first {
		if nalType(n) == 0x68 {
			t.Fatal("第二段还没收全就被切出来了")
		}
	}
	rest := p.feed(stream[8:])
	// 流式解析要等下一个 start code 才敢确认上一段结束，最后一段得 flush
	rest = append(rest, p.flush())
	all := append(first, rest...)
	if len(all) != 3 {
		t.Fatalf("应切出 3 个 NAL，实际 %d", len(all))
	}
	if nalType(all[0]) != 7 || nalType(all[1]) != 8 || nalType(all[2]) != 5 {
		t.Fatalf("NAL 类型不对：%d %d %d", nalType(all[0]), nalType(all[1]), nalType(all[2]))
	}
	if len(all[2]) != 3 {
		t.Fatalf("第三个 NAL 长度应为 3，实际 %d", len(all[2]))
	}
}

func TestMP4CodecString(t *testing.T) {
	// 0x42 profile / 0xE0 constraints / 0x1E level → avc1.42E01E
	sps := []byte{0x67, 0x42, 0xE0, 0x1E}
	if got := codecString(sps); got != "avc1.42E01E" {
		t.Fatalf("codec 串不对：%s", got)
	}
	if got := codecString(nil); got != "avc1.42E01E" {
		t.Fatalf("没有 SPS 时应给兜底串，实际 %s", got)
	}
}

func TestMP4FragmentsPlayable(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("没有 ffmpeg，跳过封装校验")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "in.h264")
	gen := exec.Command("ffmpeg", "-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=size=320x568:rate=30",
		"-t", "1", "-c:v", "libx264", "-profile:v", "baseline", "-level", "3.1",
		"-pix_fmt", "yuv420p", "-g", "30", "-f", "h264", src)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg 生成样本失败，跳过：%v %s", err, out)
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}

	nals := newAnnexBParser().feed(raw)
	if len(nals) == 0 {
		t.Fatal("样本里一个 NAL 都没切出来")
	}
	var sps, pps []byte
	for _, n := range nals {
		switch nalType(n) {
		case 7:
			sps = n
		case 8:
			pps = n
		}
	}
	if len(sps) == 0 || len(pps) == 0 {
		t.Fatal("样本里缺 SPS/PPS")
	}

	m := newMP4Muxer()
	m.setParam(sps, pps, 320, 568)
	out := m.Init()
	frames := 0
	// 同一帧可能由多个 slice 组成，按 first_mb_in_slice 归组
	var cur [][]byte
	flushFrame := func() {
		if len(cur) == 0 {
			return
		}
		isIDR := false
		for _, n := range cur {
			if nalType(n) == 5 {
				isIDR = true
			}
		}
		out = append(out, m.Segment(cur, isIDR, 3000)...)
		frames++
		cur = nil
	}
	for _, n := range nals {
		typ := nalType(n)
		switch typ {
		case 1, 5:
			if len(cur) > 0 && firstSliceOfFrame(n) {
				flushFrame()
			}
			cur = append(cur, n)
		case 7, 8:
			cur = append(cur, n) // 参数集跟在这一帧前面一起走
		}
	}
	flushFrame()
	if frames < 10 {
		t.Fatalf("样本帧数太少：%d", frames)
	}

	dst := "/tmp/hs_out.mp4"
	if err := os.WriteFile(dst, out, 0o644); err != nil {
		t.Fatal(err)
	}

	probe := exec.Command("ffprobe", "-v", "error", "-count_frames",
		"-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,height,nb_read_frames",
		"-of", "default=nw=1", dst)
	o, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe 认不出封装结果：%v\n%s", err, o)
	}
	text := string(o)
	if !strings.Contains(text, "codec_name=h264") {
		t.Fatalf("不是 h264：%s", text)
	}
	if !strings.Contains(text, "width=320") || !strings.Contains(text, "height=568") {
		t.Fatalf("尺寸不对：%s", text)
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "nb_read_frames=") {
			n, _ := strconv.Atoi(strings.TrimPrefix(line, "nb_read_frames="))
			// screenrecord 的流按「到达即封包」处理，这里只要解出来帧数接近就行
			if n < frames*8/10 {
				t.Fatalf("解出的帧数太少：%d / 写入 %d", n, frames)
			}
		}
	}
}
