package main

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// smf builds a format-0 file with the given ticks per beat and raw track
// bytes (delta times included), ending with End of Track.
func smf(tpb int, track ...byte) []byte {
	track = append(track, 0x00, 0xFF, 0x2F, 0x00)
	out := []byte{'M', 'T', 'h', 'd', 0, 0, 0, 6, 0, 0, 0, 1, byte(tpb >> 8), byte(tpb)}
	out = append(out, 'M', 'T', 'r', 'k', 0, 0, 0, byte(len(track)))
	return append(out, track...)
}

// firstNoteTick returns the tick of the first note-on with velocity > 0.
func firstNoteTick(t *testing.T, data []byte) int {
	t.Helper()
	f, err := parseMIDI(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range f.events {
		if ev.noteOn {
			return ev.tick
		}
	}
	t.Fatal("no note")
	return 0
}

func TestNoLeadInIsUnchanged(t *testing.T) {
	a := smf(100, 0x00, 0x90, 60, 100, 40, 0x80, 60, 0)
	out, lead, err := trimLeadIn([][]byte{a})
	if err != nil || lead != 0 || !bytes.Equal(out[0], a) {
		t.Fatalf("got lead %v err %v, changed=%v", lead, err, !bytes.Equal(out[0], a))
	}
}

func TestCommonLeadInKeepsTracksAligned(t *testing.T) {
	// 100 tpb, Tunu's default tempo (400000): 1 tick = 4 ms. Melody first
	// note at 60 ticks (0.24 s), bass at 200 ticks (0.8 s).
	mel := smf(100, 60, 0x90, 60, 100, 40, 0x80, 60, 0)
	bass := smf(100, 0x81, 0x48, 0x90, 40, 100, 40, 0x80, 40, 0) // 200 = 0x81 0x48
	out, lead, err := trimLeadIn([][]byte{mel, bass})
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(lead-0.24) > 1e-9 {
		t.Fatalf("lead %v, want 0.24", lead)
	}
	if got := firstNoteTick(t, out[0]); got != 0 {
		t.Fatalf("melody first note at %d, want 0", got)
	}
	if got := firstNoteTick(t, out[1]); got != 140 {
		t.Fatalf("bass first note at %d, want 140 (still 0.56 s after the melody)", got)
	}
}

func TestProgramChangeAndTempoMoveToZero(t *testing.T) {
	// Tempo 250000 µs/beat at 0, program change at 10, first note at 100
	// ticks: 100 * 0.25 s / 100 = 0.25 s.
	data := smf(100,
		0x00, 0xFF, 0x51, 0x03, 0x03, 0xD0, 0x90, // tempo 250000
		10, 0xC0, 5, // program change
		90, 0x90, 60, 100, 50, 0x80, 60, 0)
	out, lead, err := trimLeadIn([][]byte{data})
	if err != nil || math.Abs(lead-0.25) > 1e-9 {
		t.Fatalf("lead %v err %v", lead, err)
	}
	f, err := parseMIDI(out[0])
	if err != nil {
		t.Fatal(err)
	}
	if f.events[0].tempo != 250000 || f.events[0].tick != 0 {
		t.Fatalf("tempo not kept at 0: %+v", f.events[0])
	}
	if f.events[1].raw[0] != 0xC0 || f.events[1].tick != 0 {
		t.Fatalf("program change not kept at 0: %+v", f.events[1])
	}
	if !f.events[2].noteOn || f.events[2].tick != 0 {
		t.Fatalf("first note not at 0: %+v", f.events[2])
	}
}

func TestRunningStatusAndVelocityZero(t *testing.T) {
	// A note-on with velocity 0 at 20 ticks doesn't count; the first real
	// note is at 50 ticks. Running status throughout.
	data := smf(100, 20, 0x90, 60, 0, 30, 62, 100, 10, 62, 0)
	out, lead, err := trimLeadIn([][]byte{data})
	if err != nil || math.Abs(lead-0.2) > 1e-9 {
		t.Fatalf("lead %v err %v", lead, err)
	}
	if got := firstNoteTick(t, out[0]); got != 0 {
		t.Fatalf("first note at %d", got)
	}
}

func TestUnsupportedFilesAreUntouched(t *testing.T) {
	bad := []byte("MThd but not really")
	ok := smf(100, 60, 0x90, 60, 100, 40, 0x80, 60, 0)
	out, lead, err := trimLeadIn([][]byte{ok, bad})
	if err == nil || lead != 0 || !bytes.Equal(out[0], ok) || !bytes.Equal(out[1], bad) {
		t.Fatalf("want untouched with an error, got lead %v err %v", lead, err)
	}
}

func TestBuiltInSongs(t *testing.T) {
	// The built-in songs have no meaningful lead-in and must round-trip.
	files, _ := filepath.Glob("songs/*.bin")
	for _, p := range files {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parseMIDI(data)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if _, ok := f.firstNote(); !ok {
			t.Fatalf("%s: no note found", p)
		}
	}
}
