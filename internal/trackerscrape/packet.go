// Package trackerscrape reads seeder/leecher counts from UDP trackers with
// the BEP 15 scrape request (https://www.bittorrent.org/beps/bep_0015.html).
package trackerscrape

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// MaxPerScrape is how many infohashes go in one scrape request. BEP 15
// allows about 74 in a 1500-byte packet; some trackers cap it lower.
const MaxPerScrape = 70

const (
	protocolID     = 0x41727101980
	actionConnect  = 0
	actionScrape   = 2
	actionError    = 3
	connectRespLen = 16
	scrapeHdrLen   = 8
	scrapeEntryLen = 12
)

// Stats is one torrent's scrape result.
type Stats struct {
	Seeders   int // "complete"
	Completed int // "downloaded"
	Leechers  int // "incomplete"
}

func connectRequest(tid uint32) []byte {
	b := make([]byte, 16)
	binary.BigEndian.PutUint64(b[0:], protocolID)
	binary.BigEndian.PutUint32(b[8:], actionConnect)
	binary.BigEndian.PutUint32(b[12:], tid)
	return b
}

func scrapeRequest(connID uint64, tid uint32, hashes [][20]byte) []byte {
	b := make([]byte, 16+20*len(hashes))
	binary.BigEndian.PutUint64(b[0:], connID)
	binary.BigEndian.PutUint32(b[8:], actionScrape)
	binary.BigEndian.PutUint32(b[12:], tid)
	for i, h := range hashes {
		copy(b[16+20*i:], h[:])
	}
	return b
}

// TrackerError is an error message sent by the tracker (action 3).
type TrackerError string

func (e TrackerError) Error() string { return "tracker error: " + string(e) }

var errShort = errors.New("short response")

// header checks a response's action and transaction id. It returns
// errMismatch for a packet that belongs to another request.
func header(b []byte, action, tid uint32) error {
	if len(b) < 8 {
		return errShort
	}
	if got := binary.BigEndian.Uint32(b[4:]); got != tid {
		return errMismatch
	}
	switch got := binary.BigEndian.Uint32(b[0:]); got {
	case action:
		return nil
	case actionError:
		return TrackerError(b[8:])
	default:
		return fmt.Errorf("unexpected action %d", got)
	}
}

var errMismatch = errors.New("transaction id mismatch")

func parseConnect(b []byte, tid uint32) (uint64, error) {
	if err := header(b, actionConnect, tid); err != nil {
		return 0, err
	}
	if len(b) < connectRespLen {
		return 0, errShort
	}
	return binary.BigEndian.Uint64(b[8:]), nil
}

// parseScrape returns stats in request order. A tracker may answer for
// fewer hashes than asked (packet size); the rest are missing.
func parseScrape(b []byte, tid uint32, n int) ([]Stats, error) {
	if err := header(b, actionScrape, tid); err != nil {
		return nil, err
	}
	body := b[scrapeHdrLen:]
	k := min(n, len(body)/scrapeEntryLen)
	out := make([]Stats, k)
	for i := range k {
		e := body[i*scrapeEntryLen:]
		out[i] = Stats{
			Seeders:   int(int32(binary.BigEndian.Uint32(e[0:]))),
			Completed: int(int32(binary.BigEndian.Uint32(e[4:]))),
			Leechers:  int(int32(binary.BigEndian.Uint32(e[8:]))),
		}
		if out[i].Seeders < 0 || out[i].Leechers < 0 { // nonsense: drop the rest
			return out[:i], nil
		}
	}
	return out, nil
}
