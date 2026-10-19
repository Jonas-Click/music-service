package main

// Lead-in trimming for song uploads.
//
// Tunu plays every track of a song from file time 0, so all tracks share one
// time zero. Before uploading, the common lead-in is cut: everything up to the
// earliest first note across the song's tracks. A light show (led-service)
// uses the same rule, so its t=0 is the first audible note:
//
//   - a track's first note is its first note-on with velocity > 0; meta,
//     sysex and other channel events (program change, controllers, ...) don't
//     count, since Tunu makes no sound for them;
//   - the lead-in L is the minimum over all tracks with a note, in seconds,
//     each file with its own tempo map and resolution;
//   - in every track, events before L move to time 0 in their order and
//     everything after shifts back by L.
//
// A song without a lead-in is uploaded byte for byte unchanged. Anything this
// parser doesn't handle (SMPTE timing, more than one track chunk, a broken
// file) is uploaded untrimmed rather than risked.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// defaultTempo is the tempo until a file's first tempo meta, in µs per quarter
// note. Not the SMF default of 500000: Tunu's play-midi-track starts at
// 400000, and the trim has to measure time the way Tunu plays it.
const defaultTempo = 400000

type midiEvent struct {
	tick   int
	raw    []byte // full event with its status byte (running status expanded)
	tempo  int    // > 0 for a tempo meta
	noteOn bool   // note-on with velocity > 0
}

type midiFile struct {
	header []byte // the MThd chunk, written back unchanged
	tpb    int
	events []midiEvent
}

func parseMIDI(data []byte) (*midiFile, error) {
	if len(data) < 14 || string(data[0:4]) != "MThd" {
		return nil, errors.New("not a MIDI file")
	}
	hlen := int(binary.BigEndian.Uint32(data[4:8]))
	if hlen < 6 || 8+hlen > len(data) {
		return nil, errors.New("bad header")
	}
	division := binary.BigEndian.Uint16(data[12:14])
	if division&0x8000 != 0 {
		return nil, errors.New("SMPTE timing")
	}
	f := &midiFile{header: data[:8+hlen], tpb: int(division)}
	if f.tpb == 0 {
		return nil, errors.New("zero ticks per beat")
	}

	var track []byte
	for off := 8 + hlen; off+8 <= len(data); {
		clen := int(binary.BigEndian.Uint32(data[off+4 : off+8]))
		if off+8+clen > len(data) {
			return nil, errors.New("chunk runs past the end")
		}
		if string(data[off:off+4]) == "MTrk" {
			if track != nil {
				return nil, errors.New("more than one track chunk")
			}
			track = data[off+8 : off+8+clen]
		}
		off += 8 + clen
	}
	if track == nil {
		return nil, errors.New("no track chunk")
	}

	tick, i := 0, 0
	var running byte
	for i < len(track) {
		delta, n, err := readVLQ(track[i:])
		if err != nil {
			return nil, err
		}
		i += n
		tick += delta
		if i >= len(track) {
			return nil, errors.New("event missing after delta time")
		}
		status := track[i]
		ev := midiEvent{tick: tick}
		switch {
		case status == 0xFF:
			if i+2 > len(track) {
				return nil, errors.New("short meta event")
			}
			mtype := track[i+1]
			l, n, err := readVLQ(track[i+2:])
			if err != nil {
				return nil, err
			}
			end := i + 2 + n + l
			if end > len(track) {
				return nil, errors.New("meta event runs past the end")
			}
			ev.raw = track[i:end]
			if mtype == 0x51 && l == 3 {
				d := track[i+2+n:]
				ev.tempo = int(d[0])<<16 | int(d[1])<<8 | int(d[2])
			}
			i = end
			f.events = append(f.events, ev)
			if mtype == 0x2F { // End of Track
				return f, nil
			}
			continue
		case status == 0xF0 || status == 0xF7:
			l, n, err := readVLQ(track[i+1:])
			if err != nil {
				return nil, err
			}
			end := i + 1 + n + l
			if end > len(track) {
				return nil, errors.New("sysex runs past the end")
			}
			ev.raw = track[i:end]
			i = end
		default:
			if status&0x80 != 0 {
				running = status
				i++
			} else if running == 0 {
				return nil, errors.New("running status without a status byte")
			}
			size := 2
			if hi := running & 0xF0; hi == 0xC0 || hi == 0xD0 {
				size = 1
			}
			if i+size > len(track) {
				return nil, errors.New("short channel event")
			}
			ev.raw = append([]byte{running}, track[i:i+size]...)
			ev.noteOn = running&0xF0 == 0x90 && track[i+1] > 0
			i += size
		}
		f.events = append(f.events, ev)
	}
	return f, nil
}

func readVLQ(b []byte) (value, n int, err error) {
	for n < len(b) && n < 4 {
		value = value<<7 | int(b[n]&0x7F)
		n++
		if b[n-1]&0x80 == 0 {
			return value, n, nil
		}
	}
	return 0, 0, errors.New("bad variable-length number")
}

func appendVLQ(out []byte, v int) []byte {
	var tmp [4]byte
	i := len(tmp) - 1
	tmp[i] = byte(v & 0x7F)
	for v >>= 7; v > 0; v >>= 7 {
		i--
		tmp[i] = byte(v&0x7F) | 0x80
	}
	return append(out, tmp[i:]...)
}

// seconds converts a tick position to seconds with the file's tempo map.
func (f *midiFile) seconds(tick int) float64 {
	pos, tempo, sec := 0, defaultTempo, 0.0
	for _, ev := range f.events {
		if ev.tempo == 0 || ev.tick >= tick {
			continue
		}
		sec += float64(ev.tick-pos) * float64(tempo) / 1e6 / float64(f.tpb)
		pos, tempo = ev.tick, ev.tempo
	}
	return sec + float64(tick-pos)*float64(tempo)/1e6/float64(f.tpb)
}

// tickAt is the inverse of seconds, rounded to the nearest tick.
func (f *midiFile) tickAt(sec float64) int {
	pos, tempo, at := 0, defaultTempo, 0.0
	for _, ev := range f.events {
		if ev.tempo == 0 {
			continue
		}
		next := at + float64(ev.tick-pos)*float64(tempo)/1e6/float64(f.tpb)
		if next >= sec {
			break
		}
		pos, tempo, at = ev.tick, ev.tempo, next
	}
	return pos + int(math.Round((sec-at)*1e6*float64(f.tpb)/float64(tempo)))
}

// firstNote returns the time of the first note-on with velocity > 0.
func (f *midiFile) firstNote() (float64, bool) {
	for _, ev := range f.events {
		if ev.noteOn {
			return f.seconds(ev.tick), true
		}
	}
	return 0, false
}

// shifted writes the file with every event moved back by shift ticks; events
// before that move to tick 0, in order.
func (f *midiFile) shifted(shift int) []byte {
	var trk []byte
	last := 0
	for _, ev := range f.events {
		t := ev.tick - shift
		if t < 0 {
			t = 0
		}
		trk = appendVLQ(trk, t-last)
		trk = append(trk, ev.raw...)
		last = t
	}
	out := append([]byte{}, f.header...)
	out = append(out, 'M', 'T', 'r', 'k', 0, 0, 0, 0)
	binary.BigEndian.PutUint32(out[len(out)-4:], uint32(len(trk)))
	return append(out, trk...)
}

// trimLeadIn cuts the common lead-in of a song's tracks (see the top of this
// file). It returns the tracks to upload and the lead-in in seconds; on any
// problem it returns the tracks unchanged with the reason.
func trimLeadIn(tracks [][]byte) ([][]byte, float64, error) {
	files := make([]*midiFile, len(tracks))
	lead, found := math.Inf(1), false
	for i, data := range tracks {
		f, err := parseMIDI(data)
		if err != nil {
			return tracks, 0, fmt.Errorf("track %d: %w", i, err)
		}
		files[i] = f
		if t, ok := f.firstNote(); ok && t < lead {
			lead, found = t, true
		}
	}
	if !found || lead <= 0 {
		return tracks, 0, nil
	}
	out := make([][]byte, len(tracks))
	for i, f := range files {
		shift := f.tickAt(lead)
		if shift <= 0 {
			out[i] = tracks[i]
			continue
		}
		out[i] = f.shifted(shift)
		if len(out[i]) > maxSongBytes {
			return tracks, 0, fmt.Errorf("track %d is %d bytes after trimming, over %d", i, len(out[i]), maxSongBytes)
		}
	}
	return out, lead, nil
}
