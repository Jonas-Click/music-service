package main

import "testing"

func reply(playing bool, song, seq, reason int) []byte {
	p := byte(0)
	if playing {
		p = 1
	}
	return []byte{p, byte(song), 100, byte(seq), byte(reason)}
}

func resetPlaySync() {
	playSync.armed, playSync.lastSeq, playSync.lastPlaying = false, -1, false
}

func TestStartAndEnd(t *testing.T) {
	resetPlaySync()
	playSyncArm()
	if ev := playSyncReply(reply(true, 5, 1, 0)); !ev.start || ev.seq != 1 {
		t.Fatalf("first reply after play: %+v", ev)
	}
	if ev := playSyncReply(reply(true, 5, 1, 0)); ev.start || ev.end {
		t.Fatalf("volume reply counted: %+v", ev)
	}
	if ev := playSyncReply(reply(false, 0, 1, 2)); !ev.end || ev.reason != "finished" {
		t.Fatalf("finish: %+v", ev)
	}
	if ev := playSyncReply(reply(false, 0, 1, 2)); ev.end {
		t.Fatalf("second not-playing reply counted as another end: %+v", ev)
	}
}

func TestStartAfterUnlockWithSameCounter(t *testing.T) {
	// One song per unlock: Tunu's counter is 1 every time.
	resetPlaySync()
	playSyncArm()
	playSyncReply(reply(true, 3, 1, 0))
	playSyncReply(reply(false, 0, 1, 2))
	tunuPowerChanged(false) // lock
	tunuPowerChanged(true)  // unlock, Tunu boots, counter starts over
	playSyncArm()
	if ev := playSyncReply(reply(true, 3, 1, 0)); !ev.start {
		t.Fatalf("start after unlock missed: %+v", ev)
	}
}

func TestStartWithoutPlayFrameFromCounter(t *testing.T) {
	// A start the service didn't send (e.g. another tool) is still caught
	// by the counter.
	resetPlaySync()
	playSyncReply(reply(true, 2, 7, 0))
	if ev := playSyncReply(reply(true, 2, 8, 0)); !ev.start {
		t.Fatalf("new counter not counted: %+v", ev)
	}
}

func TestStoppedAndOldReply(t *testing.T) {
	resetPlaySync()
	playSyncArm()
	playSyncReply(reply(true, 2, 4, 0))
	if ev := playSyncReply(reply(false, 0, 4, 1)); !ev.end || ev.reason != "stopped" {
		t.Fatalf("stop: %+v", ev)
	}
	// Old 3-byte reply: start only after a play frame, never an end.
	resetPlaySync()
	if ev := playSyncReply([]byte{1, 2, 100}); ev.start {
		t.Fatalf("old reply without play frame counted: %+v", ev)
	}
	playSyncArm()
	if ev := playSyncReply([]byte{1, 2, 100}); !ev.start || ev.seq != -1 {
		t.Fatalf("old reply start: %+v", ev)
	}
	if ev := playSyncReply([]byte{0, 0, 100}); ev.end {
		t.Fatalf("old reply end: %+v", ev)
	}
}
