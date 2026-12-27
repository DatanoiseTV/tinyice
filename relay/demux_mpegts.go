package relay

// TSDemuxer extracts elementary stream data from MPEG-TS packets.
type TSDemuxer struct {
	audioPID     uint16
	videoPID     uint16
	onAudioData  func(data []byte, pts int64)
	onVideoFrame func(Frame)
	partial      []byte
	audio, video pesAssembler
	audioType    byte
	patParsed    bool
	pmtParsed    bool
	pmtPID       uint16
}

// NewTSDemuxer creates a new MPEG-TS demuxer.
func NewTSDemuxer() *TSDemuxer {
	return &TSDemuxer{}
}

// OnAudio registers a callback for extracted audio data.
func (d *TSDemuxer) OnAudio(fn func(data []byte, pts int64)) {
	d.onAudioData = fn
}

// OnVideo registers a callback for extracted video data.
func (d *TSDemuxer) OnVideo(fn func(data []byte, pts int64, isKeyframe bool)) {
	if fn == nil {
		d.onVideoFrame = nil
		return
	}
	d.onVideoFrame = func(f Frame) { fn(f.Data, f.PTS, f.Keyframe) }
}

// Feed retains the last incomplete packet across arbitrary SRT read boundaries.
func (d *TSDemuxer) Feed(data []byte) {
	if len(d.partial) > 0 {
		data = append(d.partial, data...)
		d.partial = nil
	}
	for len(data) >= tsPacketSize {
		if data[0] != tsSyncByte {
			data = data[1:]
			continue
		}
		d.processPacket(data[:tsPacketSize])
		data = data[tsPacketSize:]
	}
	d.partial = append(d.partial, data...)
}

// A PES spans many transport packets. H.264 frequently uses a zero PES
// length, so only the next payload start tells us when the frame ends.
type pesAssembler struct {
	data []byte
	cc   byte
}

func (p *pesAssembler) feed(payload []byte, start bool, cc byte, emit func(Frame)) {
	if start {
		if len(p.data) >= 6 && p.data[4] == 0 && p.data[5] == 0 && cc == (p.cc+1)&15 {
			p.emit(emit)
		}
		p.data = nil
	} else if p.data == nil || cc != (p.cc+1)&15 {
		// Never splice a damaged frame onto the next one.
		p.data = nil
		return
	}
	p.cc = cc
	// Bound a sender that never sends another payload start.
	if len(p.data)+len(payload) > 8<<20 {
		p.data = nil
		return
	}
	p.data = append(p.data, payload...)
	if len(p.data) < 6 {
		return
	}
	size := int(p.data[4])<<8 | int(p.data[5])
	if size != 0 && len(p.data) >= size+6 {
		p.data = p.data[:size+6]
		p.emit(emit)
		p.data = nil
	}
}

func (p *pesAssembler) emit(emit func(Frame)) {
	b := p.data
	if len(b) < 9 || b[0] != 0 || b[1] != 0 || b[2] != 1 {
		return
	}
	end := 9 + int(b[8])
	if end >= len(b) {
		return
	}
	f := Frame{Data: b[end:]}
	if b[7]&0x80 != 0 {
		if end < 14 {
			return
		}
		f.PTS = decodePTS(b[9:14])
		f.DTS = f.PTS
		if b[7]&0x40 != 0 {
			if end < 19 {
				return
			}
			f.DTS = decodePTS(b[14:19])
		}
	}
	// The assembler releases this allocation. Subscribers own immutable data.
	emit(f)
}

func (d *TSDemuxer) processPacket(pkt []byte) {
	pid := (uint16(pkt[1]&0x1F) << 8) | uint16(pkt[2])
	payloadStart := pkt[1]&0x40 != 0
	hasAdaptation := pkt[3]&0x20 != 0
	hasPayload := pkt[3]&0x10 != 0

	if !hasPayload {
		return
	}

	offset := 4
	if hasAdaptation {
		adaptLen := int(pkt[4])
		offset = 5 + adaptLen
		if offset >= tsPacketSize {
			return
		}
	}

	payload := pkt[offset:]

	switch {
	case pid == 0x0000: // PAT
		d.parsePAT(payload, payloadStart)
	case pid == d.pmtPID: // PMT
		d.parsePMT(payload, payloadStart)
	case pid == d.audioPID && d.audioPID != 0:
		if d.onAudioData != nil {
			d.audio.feed(payload, payloadStart, pkt[3]&15, func(f Frame) { d.onAudioData(f.Data, f.PTS) })
		}
	case pid == d.videoPID && d.videoPID != 0:
		if d.onVideoFrame != nil {
			d.video.feed(payload, payloadStart, pkt[3]&15, func(f Frame) {
				f.Kind = FrameVideo
				f.Keyframe = ContainsKeyframe(f.Data)
				d.onVideoFrame(f)
			})
		}
	}
}

func (d *TSDemuxer) parsePAT(payload []byte, payloadStart bool) {
	if payloadStart && len(payload) > 0 {
		// pointer_field comes off the wire; a value past the end of the
		// packet payload is malformed input, not a slice we can take.
		pointer := int(payload[0])
		if 1+pointer > len(payload) {
			return
		}
		payload = payload[1+pointer:]
	}
	if len(payload) < 12 {
		return
	}
	// table_id should be 0
	if payload[0] != 0x00 {
		return
	}
	// Program entry starts at byte 8
	// program_number(2) + reserved(3 bits) + PMT_PID(13 bits)
	if len(payload) >= 12 {
		d.pmtPID = (uint16(payload[10]&0x1F) << 8) | uint16(payload[11])
		d.patParsed = true
	}
}

func (d *TSDemuxer) parsePMT(payload []byte, payloadStart bool) {
	if payloadStart && len(payload) > 0 {
		// pointer_field comes off the wire; a value past the end of the
		// packet payload is malformed input, not a slice we can take.
		pointer := int(payload[0])
		if 1+pointer > len(payload) {
			return
		}
		payload = payload[1+pointer:]
	}
	if len(payload) < 17 {
		return
	}
	if payload[0] != 0x02 {
		return
	}
	sectionLen := int(payload[1]&0x0F)<<8 | int(payload[2])
	progInfoLen := int(payload[10]&0x0F)<<8 | int(payload[11])

	offset := 12 + progInfoLen
	endOffset := 3 + sectionLen - 4 // exclude CRC
	if endOffset > len(payload) {
		endOffset = len(payload)
	}

	for offset+5 <= endOffset {
		streamType := payload[offset]
		esPID := (uint16(payload[offset+1]&0x1F) << 8) | uint16(payload[offset+2])
		esInfoLen := int(payload[offset+3]&0x0F)<<8 | int(payload[offset+4])

		// Audio stream types: 0x03 = MP3, 0x04 = MP3, 0x0F = ADTS AAC
		if streamType == 0x03 || streamType == 0x04 || streamType == 0x0F {
			d.audioPID = esPID
			d.audioType = streamType
		}

		// Video stream types: 0x1B = H.264
		if streamType == 0x1B {
			d.videoPID = esPID
		}

		offset += 5 + esInfoLen
	}

	if d.audioPID != 0 || d.videoPID != 0 {
		d.pmtParsed = true
	}
}

// decodePTS decodes a 33-bit PTS from the 5-byte MPEG-TS format.
func decodePTS(data []byte) int64 {
	if len(data) < 5 {
		return 0
	}
	pts := int64(data[0]&0x0E) << 29
	pts |= int64(data[1]) << 22
	pts |= int64(data[2]&0xFE) << 14
	pts |= int64(data[3]) << 7
	pts |= int64(data[4]&0xFE) >> 1
	return pts
}
