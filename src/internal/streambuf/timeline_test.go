package streambuf

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
	"time"
)

// timestamp encodes a 33-bit PES timestamp (90 kHz).
func timestamp(prefix byte, t uint64) []byte {
	return []byte{
		prefix<<4 | byte(t>>29)&0x0e | 1,
		byte(t >> 22), byte(t>>14) | 1,
		byte(t >> 7), byte(t<<1) | 1,
	}
}

// pesPacket starts a frame with the given PTS and, if it differs, DTS.
func pesPacket(pid uint16, cc byte, pts, dts uint64) []byte {
	pes := []byte{0, 0, 1, 0xe0, 0, 0, 0x80, 0x80, 5}
	if pts == dts {
		pes = append(pes, timestamp(2, pts)...)
	} else {
		pes[7], pes[8] = 0xc0, 10
		pes = append(pes, timestamp(3, pts)...)
		pes = append(pes, timestamp(1, dts)...)
	}
	return tsPacket(pid, true, false, cc, pes)
}

func TestTimelineMeasuresWhatWasPlayed(t *testing.T) {
	const wrap = 1 << 33
	for name, c := range map[string]struct {
		dts  []uint64
		want time.Duration
	}{
		"nothing yet":           {nil, 0},
		"one frame":             {[]uint64{126000}, 0},
		"two seconds":           {[]uint64{126000, 216000, 306000}, 2 * time.Second},
		"audio behind video":    {[]uint64{126000, 306000, 300000}, 2 * time.Second},
		"clock wraps after 26h": {[]uint64{wrap - 90000, 0, 90000}, 2 * time.Second},
	} {
		var tl timeline
		for i, d := range c.dts {
			tl.packet(pesPacket(testVideoPID, byte(i), d+7200, d)) // B-frames: PTS after DTS
		}
		if got := tl.played(); got != c.want {
			t.Errorf("%s: played %v, want %v", name, got, c.want)
		}
	}
}

func TestTimelineIgnoresPacketsWithoutTimestamps(t *testing.T) {
	var tl timeline
	tl.packet(pesPacket(testVideoPID, 0, 90000, 90000))
	tl.packet(patPacket(0))
	tl.packet(pmtPacket(0, avStreams...))
	tl.packet(tsPacket(testVideoPID, false, false, 1, []byte{0, 0, 1, 0xe0, 0, 0, 0x80, 0x80, 5, 0xff, 0xff, 0xff, 0xff, 0xff}))
	full := tsPacket(testVideoPID, true, false, 2, nil)
	full[3], full[4] = 0x30, 200 // adaptation field longer than the packet
	tl.packet(full)
	if got := tl.played(); got != 0 {
		t.Fatalf("played %v, want 0", got)
	}
}

// A process that outputs fixed data and ends.
type dataProc struct{ io.Reader }

func (dataProc) Stop()       {}
func (dataProc) Wait() error { return nil }

// A replacement process is told how much the viewers have already played,
// so its timestamps can carry on from there.
func TestReplacementProcessContinuesTheTimeline(t *testing.T) {
	m := NewManager(Logger{})

	var mu sync.Mutex
	var offsets []time.Duration
	launch := func(src Source) (Process, error) {
		mu.Lock()
		defer mu.Unlock()
		offsets = append(offsets, src.Offset)
		start := uint64(126000) + uint64(src.Offset/time.Microsecond)*9/100
		var out []byte
		out = append(out, patPacket(0)...)
		out = append(out, pmtPacket(0, avStreams...)...)
		for i := uint64(0); i <= 10; i++ { // 10 s of video
			out = append(out, pesPacket(testVideoPID, byte(i), start+i*90000, start+i*90000)...)
		}
		return dataProc{bytes.NewReader(out)}, nil
	}

	v, err := m.Join(context.Background(), Request{Channel: "c", Launch: launch, Config: testConfig(),
		Sources: []Source{src("P", "a"), src("P", "b")}})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	readFor(t, v, 5*time.Second) // until every source has failed

	mu.Lock()
	defer mu.Unlock()
	if len(offsets) != 3 {
		t.Fatalf("%d launches, want 3", len(offsets))
	}
	if offsets[0] != 0 {
		t.Errorf("first process starts at %v, want 0", offsets[0])
	}
	for i, played := range []time.Duration{10 * time.Second, 20 * time.Second} {
		if got := offsets[i+1]; got <= played || got > played+time.Second {
			t.Errorf("process %d starts at %v, want just after %v", i+2, got, played)
		}
	}
}
