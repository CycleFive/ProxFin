package streambuf

import "time"

// Distance between the last frame of a process and the first of its
// replacement. Processes do not start at exactly the same timestamp (it
// depends on the reordering of the first frames), and a small gap is
// harmless where a step back is not.
const restartGap = 200 * time.Millisecond

// timeline measures how much of a channel was sent, by the timestamps in
// the stream. The clock on the wall does not tell: many providers start with
// a burst of several seconds.
type timeline struct {
	started bool
	last    uint64 // latest timestamp, 33 bits at 90 kHz
	ticks   int64  // from the first timestamp to the latest
}

// push inspects whole TS packets.
func (tl *timeline) push(data []byte) {
	for off := 0; off+tsPacketSize <= len(data); off += tsPacketSize {
		tl.packet(data[off : off+tsPacketSize])
	}
}

func (tl *timeline) packet(pkt []byte) {
	t, ok := frameTimestamp(pkt)
	if !ok {
		return
	}
	if !tl.started {
		tl.started, tl.last = true, t
		return
	}
	// The distance to the latest timestamp, across the wrap of the 33-bit
	// clock every 26.5 hours.
	const wrap = 1 << 33
	if ahead := (t - tl.last) % wrap; ahead < wrap/2 {
		tl.ticks += int64(ahead)
		tl.last = t
	}
}

func (tl *timeline) played() time.Duration {
	return time.Duration(tl.ticks) * time.Second / 90000
}

// next is where a replacement process continues: 0 if nothing was played.
func (tl *timeline) next() time.Duration {
	if tl.ticks == 0 {
		return 0
	}
	return tl.played() + restartGap
}

// frameTimestamp returns the decoding time of the audio or video frame that
// starts in the packet.
func frameTimestamp(pkt []byte) (uint64, bool) {
	if pkt[1]&0x40 == 0 || pkt[3]&0x10 == 0 {
		return 0, false
	}
	off := 4
	if pkt[3]&0x20 != 0 {
		off += 1 + int(pkt[4])
	}
	if off+14 > tsPacketSize {
		return 0, false
	}
	pes := pkt[off:]
	if pes[0] != 0 || pes[1] != 0 || pes[2] != 1 || pes[6]&0xc0 != 0x80 {
		return 0, false
	}

	ts := pes[9:] // PTS, followed by the DTS if they differ
	switch pes[7] >> 6 {
	case 2:
	case 3:
		if len(ts) < 10 {
			return 0, false
		}
		ts = ts[5:]
	default:
		return 0, false
	}
	return uint64(ts[0]>>1&7)<<30 | uint64(ts[1])<<22 | uint64(ts[2]>>1)<<15 | uint64(ts[3])<<7 | uint64(ts[4]>>1), true
}
