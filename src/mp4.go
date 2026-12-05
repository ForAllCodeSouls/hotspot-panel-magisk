package main

// H.264 → fMP4 封装。
//
// 为什么要自己写：`screencap -p` 一帧要 760ms（PNG 的 zlib 压缩全在 CPU 上），
// 这个速度做不出能用的投屏。scrcpy 这类成熟方案走的是完全不同的路子——
// 让系统自己的 MediaCodec 硬编 H.264，再一路直传，一帧几毫秒。
// Android 自带 `screenrecord --output-format=h264`，正好能吐出裸码流，
// 但浏览器不认裸 H.264：MSE 只吃 mp4/ts 容器，Chrome 又不支持 ts。
// 所以这里把 annex-b 切成 NAL、套上 fMP4 的盒子，交给前端 MSE 播。
//
// 盒子结构只做「分片 mp4」需要的最小集合：
//   init   = ftyp + moov（含 avcC，描述 SPS/PPS）
//   每帧   = moof + mdat（一个 sample）
// 时间戳按「实际到达间隔」给，不用固定帧率——screenrecord 只在画面变化时
// 才出帧，写死 30fps 会让静止画面之后的动作整体加速。

import (
	"encoding/binary"
	"errors"
	"strings"
)

// annexBParser 从字节流里切出完整的 NAL。
// 最后一个 start code 之后的数据可能还没收全，留到下次。
type annexBParser struct {
	buf []byte
	// 首帧还没见到 start code 时可能读到半截，上限防止内存被垃圾喂爆
	limit int
}

func newAnnexBParser() *annexBParser {
	return &annexBParser{limit: 8 << 20}
}

type startCode struct {
	begin int // start code 第一个 0x00 的位置
	end   int // 紧跟在 start code 之后的第一个字节
}

func findStartCodes(b []byte) []startCode {
	var out []startCode
	for i := 0; i+2 < len(b); i++ {
		if b[i] != 0 || b[i+1] != 0 {
			continue
		}
		if b[i+2] == 1 {
			// 前面若还有一个 0x00，属于 4 字节 start code，归它
			if i > 0 && b[i-1] == 0 {
				out = append(out, startCode{begin: i - 1, end: i + 3})
			} else {
				out = append(out, startCode{begin: i, end: i + 3})
			}
			i += 2
		}
	}
	return out
}

// feed 吃进一段新数据，返回其中已经完整的 NAL（不含 start code）。
func (p *annexBParser) feed(chunk []byte) [][]byte {
	p.buf = append(p.buf, chunk...)
	if len(p.buf) > p.limit {
		// 一直找不到 start code 说明喂进来的不是 H.264，丢掉重新对齐
		p.buf = p.buf[len(p.buf)-1024:]
		return nil
	}
	starts := findStartCodes(p.buf)
	if len(starts) < 2 {
		return nil
	}
	var out [][]byte
	for i := 0; i < len(starts)-1; i++ {
		from, to := starts[i].end, starts[i+1].begin
		if to > from {
			nal := make([]byte, to-from)
			copy(nal, p.buf[from:to])
			out = append(out, nal)
		}
	}
	last := starts[len(starts)-1]
	rest := make([]byte, len(p.buf)-last.begin)
	copy(rest, p.buf[last.begin:])
	p.buf = rest
	return out
}

// flush 取出缓冲区里最后一段。流结束时用——没有后续 start code 的话，
// 最后一个 NAL 会一直留在 buf 里发不出去。
func (p *annexBParser) flush() []byte {
	starts := findStartCodes(p.buf)
	if len(starts) == 0 {
		p.buf = p.buf[:0]
		return nil
	}
	last := starts[len(starts)-1]
	out := make([]byte, len(p.buf)-last.end)
	copy(out, p.buf[last.end:])
	p.buf = p.buf[:0]
	return out
}

func nalType(nal []byte) int {
	if len(nal) == 0 {
		return 0
	}
	return int(nal[0] & 0x1f)
}

// firstSliceOfFrame 判断这个 VCL NAL 是不是一帧的第一片。
// H.264 把 first_mb_in_slice 放在 slice header 的最前面，第一个比特为 1
// 就表示 0（ue(v) 编码），也就是这一帧的起始片。
func firstSliceOfFrame(nal []byte) bool {
	return len(nal) > 1 && nal[1]&0x80 != 0
}

// ---------------------------------------------------------------- 盒子

func u16(v int) []byte {
	b := make([]byte, 2)
	binary.BigEndian.PutUint16(b, uint16(v))
	return b
}

func u32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

func u64(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

// box 拼一个普通盒子：size + type + payload。
func box(typ string, parts ...[]byte) []byte {
	n := 8
	for _, p := range parts {
		n += len(p)
	}
	out := make([]byte, 0, n)
	out = append(out, u32(uint32(n))...)
	out = append(out, typ...)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// fullBox 带 version/flags 的盒子。
func fullBox(typ string, ver byte, flags uint32, parts ...[]byte) []byte {
	head := []byte{ver, byte(flags >> 16), byte(flags >> 8), byte(flags)}
	return box(typ, append([][]byte{head}, parts...)...)
}

// ---------------------------------------------------------------- muxer

// mp4Muxer 把一路 H.264 包成 fMP4。非并发安全，由 video hub 串行调用。
type mp4Muxer struct {
	sps   []byte
	pps   []byte
	codec string // avc1.PPCCLL，给前端建 SourceBuffer 用
	w, h  int

	seq      uint32
	baseTime uint64 // 90kHz
	started  bool
}

func newMP4Muxer() *mp4Muxer {
	return &mp4Muxer{}
}

// codecString 从 SPS 的前三个字节拼 avc1.PPCCLL。
// MSE 的 mime 必须和码流真实 profile/level 一致，写错就是整条流不播。
func codecString(sps []byte) string {
	if len(sps) < 4 {
		return "avc1.42E01E"
	}
	const hex = "0123456789ABCDEF"
	b := []byte{'a', 'v', 'c', '1', '.'}
	for _, v := range sps[1:4] {
		b = append(b, hex[v>>4], hex[v&0x0f])
	}
	return string(b)
}

// setParam 收下 SPS/PPS，算出 codec 串与画面尺寸。
func (m *mp4Muxer) setParam(sps, pps []byte, w, h int) {
	m.sps = append([]byte{}, sps...)
	m.pps = append([]byte{}, pps...)
	m.codec = codecString(sps)
	m.w, m.h = w, h
}

func (m *mp4Muxer) ready() bool {
	return len(m.sps) > 0 && len(m.pps) > 0 && m.w > 0
}

// avcC 是 avc1 盒子里的解码器配置，装着 SPS/PPS。
func (m *mp4Muxer) avcC() []byte {
	payload := []byte{
		1,        // configurationVersion
		m.sps[1], // AVCProfileIndication
		m.sps[2], // profile_compatibility
		m.sps[3], // AVCLevelIndication
		0xff,     // 6 位保留 + lengthSizeMinusOne=3（NAL 长度前缀 4 字节）
		0xe1,     // 3 位保留 + numOfSequenceParameterSets=1
	}
	payload = append(payload, u16(len(m.sps))...)
	payload = append(payload, m.sps...)
	payload = append(payload, 1) // numOfPictureParameterSets
	payload = append(payload, u16(len(m.pps))...)
	payload = append(payload, m.pps...)

	// ISO 14496-15 规定：profile 为 100/110/122/144（High 系列）时，
	// avcC 后面必须再跟色度格式和位深，否则严格的解析器会认为这段
	// 描述不完整。一加 8T 的 screenrecord 吐的是 avc1.64002A（High 4.2），
	// 正好命中这一条，必须补。
	switch m.sps[1] {
	case 100, 110, 122, 144:
		payload = append(payload,
			0xfd, // 6 位保留 + chroma_format=1（4:2:0）
			0xf8, // 5 位保留 + bit_depth_luma_minus8=0
			0xf8, // 5 位保留 + bit_depth_chroma_minus8=0
			0x00, // numOfSequenceParameterSetExt
		)
	}
	return box("avcC", payload)
}

// Init 生成 init segment：ftyp + moov。
func (m *mp4Muxer) Init() []byte {
	ftyp := box("ftyp",
		[]byte("isom"),
		u32(0x200),
		[]byte("isomiso5avc1iso6"),
	)

	// ---- mvhd
	mvhd := fullBox("mvhd", 0, 0,
		u32(0), u32(0), // creation / modification
		u32(1000), u32(0), // timescale / duration（分片 mp4 里 duration 写 0）
		u32(0x00010000),        // rate 1.0
		u16(0x0100),            // volume 1.0
		u16(0), u32(0), u32(0), // reserved
		// unity matrix
		u32(0x00010000), u32(0), u32(0),
		u32(0), u32(0x00010000), u32(0),
		u32(0), u32(0), u32(0x40000000),
		u32(0), u32(0), u32(0), u32(0), u32(0), u32(0), // pre_defined
		u32(2), // next_track_id
	)

	// ---- tkhd
	tkhd := fullBox("tkhd", 0, 0x000007,
		u32(0), u32(0),
		u32(1),         // track_id
		u32(0),         // reserved
		u32(0),         // duration
		u32(0), u32(0), // reserved
		u16(0), u16(0), // layer / alternate_group
		u16(0), u16(0), // volume / reserved
		u32(0x00010000), u32(0), u32(0),
		u32(0), u32(0x00010000), u32(0),
		u32(0), u32(0), u32(0x40000000),
		u32(uint32(m.w)<<16), u32(uint32(m.h)<<16),
	)

	// ---- mdhd
	mdhd := fullBox("mdhd", 0, 0,
		u32(0), u32(0),
		u32(90000), u32(0), // timescale 90kHz
		u16(0x55c4), // language "und"
		u16(0),
	)

	hdlr := fullBox("hdlr", 0, 0,
		u32(0), []byte("vide"), u32(0), u32(0), u32(0),
		[]byte("VideoHandler\x00"),
	)

	vmhd := fullBox("vmhd", 0, 1, u16(0), u16(0), u16(0), u16(0))

	dref := fullBox("dref", 0, 0, u32(1), fullBox("url ", 0, 1))
	dinf := box("dinf", dref)

	avc1Payload := [][]byte{
		{0, 0, 0, 0, 0, 0}, // reserved
		u16(1),             // data_reference_index
		u16(0), u16(0),     // pre_defined / reserved
		u32(0), u32(0), u32(0), // pre_defined[3]
		u16(m.w), u16(m.h),
		u32(0x00480000), u32(0x00480000), // 72dpi
		u32(0),           // reserved
		u16(1),           // frame_count
		make([]byte, 32), // compressorname
		u16(0x0018),      // depth 24
		u16(0xffff),      // pre_defined = -1
		m.avcC(),
	}
	stsd := fullBox("stsd", 0, 0, u32(1), box("avc1", avc1Payload...))
	// 分片 mp4 的 sample 表留空，真正的数据在 moof 里
	stts := fullBox("stts", 0, 0, u32(0))
	stsc := fullBox("stsc", 0, 0, u32(0))
	stsz := fullBox("stsz", 0, 0, u32(0), u32(0))
	stco := fullBox("stco", 0, 0, u32(0))
	stbl := box("stbl", stsd, stts, stsc, stsz, stco)

	minf := box("minf", vmhd, dinf, stbl)
	mdia := box("mdia", mdhd, hdlr, minf)
	trak := box("trak", tkhd, mdia)

	trex := fullBox("trex", 0, 0,
		u32(1), // track_id
		u32(1), // default_sample_description_index
		u32(0), // default_sample_duration
		u32(0), // default_sample_size
		u32(0), // default_sample_flags
	)
	mvex := box("mvex", trex)
	moov := box("moov", mvhd, trak, mvex)

	return append(ftyp, moov...)
}

// sampleFlags：IDR 标同步点，其余标「依赖前一帧」。
func sampleFlags(isIDR bool) uint32 {
	if isIDR {
		return 0x02000000 // depends_on=2 (I frame)
	}
	return 0x01010000 // depends_on=1 | non_sync=1
}

// Segment 把一帧封装成 moof + mdat。
//
// nals 是一帧内的若干裸 NAL（annex-b 切出来的）。mp4 的 sample 不是
// annex-b：avcC 声明了 lengthSizeMinusOne=3，所以每个 NAL 前要补 4 字节
// 长度前缀，且不能带 start code——直接塞裸 NAL 会让解码器把 NAL 头当成
// 长度读，整条流报废。
//
// durationTicks 用 90kHz 计时；调用方按实际到达间隔给，别写死。
func (m *mp4Muxer) Segment(nals [][]byte, isIDR bool, durationTicks uint32) []byte {
	var sample []byte
	for _, n := range nals {
		if len(n) == 0 {
			continue
		}
		sample = append(sample, u32(uint32(len(n)))...)
		sample = append(sample, n...)
	}
	if len(sample) == 0 {
		return nil
	}
	if !m.started {
		m.started = true
	}
	if durationTicks == 0 {
		durationTicks = 3000 // 兜底 30fps
	}
	m.seq++

	// 先占位算长度：tfhd/tfdt/trun 长度固定，data_offset = moof 长度 + mdat 头 8 字节
	tfhd := fullBox("tfhd", 0, 0x020000, // default-base-is-moof
		u32(1), // track_id
	)
	tfdt := fullBox("tfdt", 1, 0, u64(m.baseTime))
	trun := fullBox("trun", 0, 0x000701, // data-offset | duration | size | flags
		u32(1), // sample_count
		u32(0), // data_offset（下面回填）
		u32(durationTicks),
		u32(uint32(len(sample))),
		u32(sampleFlags(isIDR)),
	)
	traf := box("traf", tfhd, tfdt, trun)
	mfhd := fullBox("mfhd", 0, 0, u32(m.seq))
	moof := box("moof", mfhd, traf)

	// 回填 data_offset：trun 里那 4 字节在 moof 内的偏移
	// 布局：moof(8) mfhd(16) traf(8) tfhd(8+8=16) tfdt(8+8=16) trun(8+8+4+4)
	off := len(moof) + 8
	trunPayloadOffset := len(moof) - len(trun) + 16 // trun 头 8 + fullbox 4
	binary.BigEndian.PutUint32(moof[trunPayloadOffset:], uint32(off))

	mdat := box("mdat", sample)
	out := make([]byte, 0, len(moof)+len(mdat))
	out = append(out, moof...)
	out = append(out, mdat...)

	m.baseTime += uint64(durationTicks)
	return out
}

// ---------------------------------------------------------------- 校验

// errNoParam 表示还没拿到 SPS/PPS，不能出 init segment。
var errNoParam = errors.New("还没有 SPS/PPS")

// Codec 返回给前端用的 mime codec 串。
func (m *mp4Muxer) Codec() string {
	if m.codec == "" {
		return "avc1.42E01E"
	}
	if !strings.Contains(m.codec, ".") {
		return "avc1.42E01E"
	}
	return m.codec
}
