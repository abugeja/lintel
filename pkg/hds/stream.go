package hds

import (
	"sync"
	"time"
)

// ChunkSize is the largest piece of a fragment sent in one dataSend/data event.
const ChunkSize = 0x40000 // 256 KiB, as HAP-NodeJS

// ackTimeout frees a stream whose controller never acknowledges endOfStream.
const ackTimeout = 12 * time.Second

// dataSend stream types.
const (
	TypeRecording = "ipcamera.recording"
	TypeSnapshot  = "ipcamera.snapshot" // iOS 27 fetches tile snapshots over HDS
)

// OpenRequest is a controller's dataSend/open.
type OpenRequest struct {
	Conn     *Conn
	StreamID int64
	Type     string // TypeRecording or TypeSnapshot
	Target   string // "controller"
	Reason   string // e.g. "motion"
	reqID    int64
}

// Reject answers the open request with a dataSend close reason.
func (r *OpenRequest) Reject(reason int) {
	_ = r.Conn.SendResponse("dataSend", "open", r.reqID, StatusProtocolSpecific, map[string]any{"status": reason})
}

// Accept answers the open request with success and returns the stream to write
// the recording into.
func (r *OpenRequest) Accept() (*SendStream, error) {
	st := &SendStream{conn: r.Conn, id: r.StreamID, done: make(chan struct{}), reason: -1}
	r.Conn.mu.Lock()
	if r.Conn.closed {
		r.Conn.mu.Unlock()
		return nil, ErrClosed
	}
	r.Conn.streams[r.StreamID] = st
	r.Conn.mu.Unlock()
	if err := r.Conn.SendResponse("dataSend", "open", r.reqID, StatusSuccess, map[string]any{"status": StatusSuccess}); err != nil {
		st.finish(ReasonUnexpectedFailure)
		return nil, err
	}
	return st, nil
}

// SendStream delivers one recording: an fMP4 init segment followed by fragments.
type SendStream struct {
	conn *Conn
	id   int64

	mu       sync.Mutex
	seq      int64 // dataSequenceNumber of the next fragment
	sentInit bool
	ended    bool // endOfStream sent
	reason   int  // close reason once done, -1 while open
	done     chan struct{}
	timer    *time.Timer

	// Tap, if set before the first write, sees every init segment (init
	// true) and fragment sent on the stream, e.g. to upload the clip.
	Tap func(init bool, b []byte)
}

// ID is the controller-assigned stream id.
func (s *SendStream) ID() int64 { return s.id }

// Done is closed when the controller acknowledges or closes the stream, or the
// connection drops.
func (s *SendStream) Done() <-chan struct{} { return s.done }

// Reason is the close reason after Done (ReasonNormal for an acknowledged
// stream, ReasonUnexpectedFailure if the connection dropped, -1 while open).
func (s *SendStream) Reason() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}

// WriteInit sends the fMP4 initialisation segment (ftyp + moov). It must be
// the first thing written.
func (s *SendStream) WriteInit(b []byte) error {
	s.mu.Lock()
	if s.sentInit {
		s.mu.Unlock()
		return errorf("init already sent")
	}
	s.sentInit = true
	s.mu.Unlock()
	if s.Tap != nil {
		s.Tap(true, b)
	}
	return s.write("mediaInitialization", b, false)
}

// WriteFragment sends one fMP4 fragment (moof + mdat). Set last on the final
// fragment of the recording; the controller then acknowledges the stream.
func (s *SendStream) WriteFragment(b []byte, last bool) error {
	s.mu.Lock()
	ok := s.sentInit
	s.mu.Unlock()
	if !ok {
		return errorf("fragment before init")
	}
	if s.Tap != nil {
		s.Tap(false, b)
	}
	return s.write("mediaFragment", b, last)
}

// WriteImage sends a JPEG on a snapshot stream as one "image" item.
func (s *SendStream) WriteImage(jpeg []byte) error {
	if len(jpeg) < 4 || jpeg[0] != 0xFF || jpeg[1] != 0xD8 {
		return errorf("snapshot is not a JPEG")
	}
	return s.write("image", jpeg, true)
}

func (s *SendStream) write(dataType string, b []byte, last bool) error {
	s.mu.Lock()
	if s.reason != -1 || s.ended {
		s.mu.Unlock()
		return ErrClosed
	}
	s.seq++
	seq := s.seq
	s.mu.Unlock()

	chunk := int64(1)
	off := 0
	for {
		end := min(off+ChunkSize, len(b))
		lastChunk := end >= len(b)
		meta := map[string]any{
			"dataType":                dataType,
			"dataSequenceNumber":      seq,
			"dataChunkSequenceNumber": chunk,
			"isLastDataChunk":         lastChunk,
		}
		if chunk == 1 {
			meta["dataTotalSize"] = int64(len(b))
		}
		ev := map[string]any{
			"streamId": s.id,
			"packets": []any{map[string]any{
				"data":     b[off:end],
				"metadata": meta,
			}},
		}
		if lastChunk && last {
			ev["endOfStream"] = true
		}
		if err := s.conn.SendEvent("dataSend", "data", ev); err != nil {
			s.finish(ReasonUnexpectedFailure)
			return err
		}
		if lastChunk {
			break
		}
		off = end
		chunk++
	}
	if last {
		s.mu.Lock()
		s.ended = true
		s.timer = time.AfterFunc(ackTimeout, func() { s.finish(ReasonTimeout) })
		s.mu.Unlock()
	}
	return nil
}

// Close ends the stream from the accessory side with reason (use
// ReasonNormal only after the last fragment).
func (s *SendStream) Close(reason int) {
	s.mu.Lock()
	open := s.reason == -1
	s.mu.Unlock()
	if !open {
		return
	}
	_ = s.conn.SendEvent("dataSend", "close", map[string]any{"streamId": s.id, "reason": reason})
	s.finish(reason)
}

func (s *SendStream) finish(reason int) {
	s.mu.Lock()
	if s.reason != -1 {
		s.mu.Unlock()
		return
	}
	s.reason = reason
	if s.timer != nil {
		s.timer.Stop()
	}
	s.mu.Unlock()
	s.conn.mu.Lock()
	delete(s.conn.streams, s.id)
	s.conn.mu.Unlock()
	close(s.done)
}
