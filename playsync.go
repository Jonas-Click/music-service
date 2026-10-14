package main

// Song start and end events for other services (a light show in led-service
// plays in time with the music), and what is already uploaded to Tunu.
//
// Start: Tunu's Music_Status (0x7E6) reply carries a start counter (byte3)
// that goes up on every song start. A playing reply is a new start if the
// counter differs from the last one seen, or if it is the first playing reply
// since music-service sent a play frame: the last-seen counter is cleared on
// every play frame and whenever Tunu powers up, since its counter starts over
// at every boot. Volume and status-request replies keep the counter, so they
// never count. A resent play restarts the song on Tunu, and correctly counts as
// a new start.
//
// End: byte4 says why the song ended (1 stopped, 2 finished); an end is a
// playing reply followed by a not-playing one.
//
// Both write the music hash and publish the field name on music:status:
// start_seq, song and then start_nanos (published); end_nanos and then
// end_reason (published). The timestamp is when the reply arrived; the song
// started a few ms before. An app.lisp with the old 3-byte reply gets start
// events (first playing reply after a play frame, no start_seq) and no end
// events.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"log"
	"math"
	"strconv"
	"sync"
	"time"
)

const (
	statusChannel = "music:status"

	statusStartNanos = "start_nanos"
	statusStartSeq   = "start_seq"
	statusEndNanos   = "end_nanos"
	statusEndReason  = "end_reason"

	canStatusLenExt = 5 // 0x7E6 with start counter and end reason

	endReasonStopped  = 1
	endReasonFinished = 2
)

var playSync struct {
	mu          sync.Mutex
	armed       bool // a play frame went out since the last start
	lastSeq     int  // -1: none seen since the last play frame / power-up
	lastPlaying bool
}

func init() { playSync.lastSeq = -1 }

// playSyncArm is called for every play frame sent.
func playSyncArm() {
	playSync.mu.Lock()
	playSync.armed, playSync.lastSeq = true, -1
	playSync.mu.Unlock()
}

// tunuPowerChanged is called when Tunu gains or loses power (vehicle state
// into or out of parked/ready-to-drive). Tunu's start counter and its uploaded
// song are gone after either.
func tunuPowerChanged(powered bool) {
	playSync.mu.Lock()
	playSync.lastSeq, playSync.lastPlaying = -1, false
	playSync.mu.Unlock()
	residentClear()
}

type playEvent struct {
	start, end bool
	seq        int // -1 with the old 3-byte reply
	song       int
	reason     string
}

// playSyncReply classifies a Music_Status reply.
func playSyncReply(data []byte) playEvent {
	playing, song := data[0] != 0, int(data[1])
	ext := len(data) >= canStatusLenExt
	ev := playEvent{seq: -1, song: song}

	playSync.mu.Lock()
	defer playSync.mu.Unlock()
	if playing {
		if ext {
			ev.seq = int(data[3])
			ev.start = playSync.armed || ev.seq != playSync.lastSeq
			playSync.lastSeq = ev.seq
		} else {
			ev.start = playSync.armed
		}
		if ev.start {
			playSync.armed = false
		}
	} else if ext && playSync.lastPlaying {
		ev.end = true
		ev.reason = "stopped"
		if data[4] == endReasonFinished {
			ev.reason = "finished"
		}
	}
	playSync.lastPlaying = playing
	return ev
}

// publishPlayEvent writes a start or end into the status hash and publishes
// it on music:status. Called from canReader on its own connection.
func publishPlayEvent(conn *redisConn, ev playEvent, at time.Time) {
	nanos := strconv.FormatInt(at.UnixNano(), 10)
	set := func(field, value, notify string) {
		if err := conn.hset(statusHash, field, value, notify); err != nil {
			log.Printf("status: hset %s failed: %v", field, err)
		}
	}
	switch {
	case ev.start:
		seq := ""
		if ev.seq >= 0 {
			seq = strconv.Itoa(ev.seq)
		}
		set(statusStartSeq, seq, "")
		set("song", strconv.Itoa(ev.song), "")
		set(statusStartNanos, nanos, statusChannel)
		log.Printf("status: song %d started (seq %s)", ev.song, seq)
	case ev.end:
		set(statusEndNanos, nanos, "")
		set(statusEndReason, ev.reason, statusChannel)
		log.Printf("status: song %s", ev.reason)
	}
}

// What is uploaded to Tunu right now, keyed by its content, so a play can
// skip the upload. Cleared on any upload and when Tunu loses or gains power.
var resident struct {
	mu  sync.Mutex
	key string
}

func residentClear() {
	resident.mu.Lock()
	resident.key = ""
	resident.mu.Unlock()
}

func residentIs(key string) bool {
	resident.mu.Lock()
	defer resident.mu.Unlock()
	return key != "" && resident.key == key
}

func residentSet(key string) {
	resident.mu.Lock()
	resident.key = key
	resident.mu.Unlock()
}

// songUpload is what uploadSong sends for a song: the tracks with the common
// lead-in trimmed, and a key over exactly that content.
type songUpload struct {
	tracks [][]byte
	key    string
	lead   float64
}

func prepareSongUpload(song Song) (songUpload, error) {
	var raw [][]byte
	for _, t := range song.Tracks {
		data, err := songTrackBytes(t)
		if err != nil {
			return songUpload{}, err
		}
		raw = append(raw, data)
	}
	tracks, lead, err := trimLeadIn(raw)
	if err != nil {
		log.Printf("upload: song %d uploaded untrimmed: %v", song.Number, err)
	}
	h := sha256.New()
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(song.Number))
	h.Write(b[:])
	for slot, data := range tracks {
		t := song.Tracks[slot]
		h.Write([]byte{byte(slot), byte(math.Round(t.Volume * 10)), byte(math.Round(t.Decay * 100))})
		binary.BigEndian.PutUint32(b[:], uint32(len(data)))
		h.Write(b[:])
		h.Write(data)
	}
	return songUpload{tracks: tracks, key: hex.EncodeToString(h.Sum(nil)), lead: lead}, nil
}
