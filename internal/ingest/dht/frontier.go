package dht

import (
	"net"
	"sync"
	"time"
)

// frontier is the set of DHT nodes the sampler queries, each with the time
// it may next be asked (BEP 51 "interval").
type frontier struct {
	mu    sync.Mutex
	max   int
	nodes map[string]*node
	order []string // round-robin over keys
	pos   int
}

type node struct {
	addr *net.UDPAddr
	next time.Time
}

func newFrontier(max int) *frontier {
	return &frontier{max: max, nodes: map[string]*node{}}
}

// add records a node; known nodes keep their schedule. Full: ignored.
func (f *frontier) add(addr *net.UDPAddr) {
	if addr == nil || addr.Port == 0 || addr.IP.IsUnspecified() || addr.IP.IsLoopback() || addr.IP.IsPrivate() {
		return
	}
	k := addr.String()
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.nodes[k]; ok || len(f.nodes) >= f.max {
		return
	}
	f.nodes[k] = &node{addr: addr}
	f.order = append(f.order, k)
}

// next returns a node that may be queried now and reserves it for the
// given time (the query's own timeout), or nil if none is due.
func (f *frontier) next(now time.Time, reserve time.Duration) *net.UDPAddr {
	f.mu.Lock()
	defer f.mu.Unlock()
	for range len(f.order) {
		f.pos = (f.pos + 1) % len(f.order)
		n := f.nodes[f.order[f.pos]]
		if n != nil && !now.Before(n.next) {
			n.next = now.Add(reserve)
			return n.addr
		}
	}
	return nil
}

// schedule sets when a node may be asked again.
func (f *frontier) schedule(addr *net.UDPAddr, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := f.nodes[addr.String()]; n != nil {
		n.next = at
	}
}

// drop forgets a node (no answer).
func (f *frontier) drop(addr *net.UDPAddr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := addr.String()
	if _, ok := f.nodes[k]; !ok {
		return
	}
	delete(f.nodes, k)
	for i, o := range f.order {
		if o == k {
			f.order = append(f.order[:i], f.order[i+1:]...)
			break
		}
	}
	if f.pos >= len(f.order) {
		f.pos = 0
	}
}

func (f *frontier) len() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.nodes)
}

// seenSet remembers recently seen infohashes in two generations, so memory
// stays bounded (at most 2×max) while recent hashes are not refetched.
type seenSet struct {
	mu        sync.Mutex
	max       int
	cur, prev map[[20]byte]struct{}
}

func newSeenSet(max int) *seenSet {
	return &seenSet{max: max, cur: map[[20]byte]struct{}{}, prev: map[[20]byte]struct{}{}}
}

// add reports whether h is new, and remembers it.
func (s *seenSet) add(h [20]byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.cur[h]; ok {
		return false
	}
	if _, ok := s.prev[h]; ok {
		s.cur[h] = struct{}{}
		return false
	}
	if len(s.cur) >= s.max {
		s.prev, s.cur = s.cur, map[[20]byte]struct{}{}
	}
	s.cur[h] = struct{}{}
	return true
}
