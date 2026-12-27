package relay

import (
	"bytes"
	"testing"
)

func TestTSDemuxerRoundTrip(t *testing.T) {
	// Use the TSMuxer to create a segment, then demux it
	muxer := NewTSMuxer()
	originalData := []byte("fake-mp3-audio-data-for-testing-purposes-1234567890")
	tsData := muxer.MuxMP3Segment(originalData, 90000)

	demuxer := NewTSDemuxer()
	var receivedAudio []byte
	var receivedPTS int64

	demuxer.OnAudio(func(data []byte, pts int64) {
		receivedAudio = append(receivedAudio, data...)
		if pts != 0 {
			receivedPTS = pts
		}
	})

	demuxer.Feed(tsData)

	if len(receivedAudio) == 0 {
		t.Fatal("demuxer received no audio data")
	}

	// The demuxed audio should contain our original data
	found := false
	for i := 0; i <= len(receivedAudio)-len(originalData); i++ {
		match := true
		for j := 0; j < len(originalData); j++ {
			if receivedAudio[i+j] != originalData[j] {
				match = false
				break
			}
		}
		if match {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("original audio data not found in demuxed output (got %d bytes)", len(receivedAudio))
	}

	if receivedPTS != 90000 {
		t.Fatalf("expected PTS 90000, got %d", receivedPTS)
	}
}

func TestDecodePTS(t *testing.T) {
	// Encode PTS=90000 and decode it back
	encoded := encodePTS(90000)
	decoded := decodePTS(encoded)
	if decoded != 90000 {
		t.Fatalf("PTS round-trip failed: expected 90000, got %d", decoded)
	}
}

func TestTSDemuxerSplitReads(t *testing.T) {
	audio := bytes.Repeat([]byte{0xaa}, 450)
	video := append([]byte{0, 0, 1, 0x65}, bytes.Repeat([]byte{0xcc}, 700)...)
	ts := NewTSMuxer().MuxAVSegment(audio, video, 90000, 120000, audioStreamTypeAAC)
	d := NewTSDemuxer()
	var a, v int
	d.OnAudio(func(data []byte, pts int64) {
		if pts != 90000 || !bytes.Equal(data, audio) {
			t.Errorf("audio %d bytes, PTS %d", len(data), pts)
		}
		a++
	})
	d.OnVideo(func(data []byte, pts int64, key bool) {
		if pts != 120000 || !key || !bytes.Equal(data, video) {
			t.Errorf("video %d bytes, PTS %d, key %v", len(data), pts, key)
		}
		v++
	})
	for len(ts) > 0 {
		n := min(len(ts), 97)
		d.Feed(ts[:n])
		ts = ts[n:]
	}
	if a != 1 || v != 1 {
		t.Fatalf("audio/video callbacks %d/%d", a, v)
	}
}

func TestSRTADTSAcrossPES(t *testing.T) {
	frame := append(BuildADTSHeader(1, 3, 2, 5), 1, 2, 3, 4, 5)
	var a srtADTS
	var got []Frame
	publish := func(f Frame) { got = append(got, f) }
	a.push(append(append([]byte(nil), frame...), frame[:4]...), 90000, publish)
	a.push(append(append([]byte(nil), frame[4:]...), frame...), 93840, publish)
	if len(got) != 3 {
		t.Fatalf("received %d frames", len(got))
	}
	for i, f := range got {
		if f.PTS != 90000+int64(i)*1920 || f.DTS != f.PTS || !bytes.Equal(f.Data, frame) {
			t.Errorf("wrong ADTS frame %d: %+v", i, f)
		}
	}
}
