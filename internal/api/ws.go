package api

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"cellbox/internal/sandbox"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

type wsConn struct {
	conn net.Conn
	br   *bufio.Reader
	mu   sync.Mutex
}

func upgradeWebSocket(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return nil, io.ErrUnexpectedEOF
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack not supported", http.StatusInternalServerError)
		return nil, io.ErrUnexpectedEOF
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}

	h := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(h[:])
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := conn.Write([]byte(resp)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &wsConn{conn: conn, br: rw.Reader}, nil
}

func (wc *wsConn) Close() error {
	return wc.conn.Close()
}

func (wc *wsConn) WriteText(msg string) error {
	wc.mu.Lock()
	defer wc.mu.Unlock()

	payload := []byte(msg)
	var hdr []byte
	n := len(payload)
	switch {
	case n <= 125:
		hdr = []byte{0x81, byte(n)}
	case n <= 65535:
		hdr = make([]byte, 4)
		hdr[0], hdr[1] = 0x81, 126
		binary.BigEndian.PutUint16(hdr[2:], uint16(n))
	default:
		hdr = make([]byte, 10)
		hdr[0], hdr[1] = 0x81, 127
		binary.BigEndian.PutUint64(hdr[2:], uint64(n))
	}
	if _, err := wc.conn.Write(hdr); err != nil {
		return err
	}
	_, err := wc.conn.Write(payload)
	return err
}

func (wc *wsConn) ReadText() (string, error) {
	for {
		b0, err := wc.br.ReadByte()
		if err != nil {
			return "", err
		}
		b1, err := wc.br.ReadByte()
		if err != nil {
			return "", err
		}
		opcode := b0 & 0x0F
		masked := (b1 & 0x80) != 0
		length := uint64(b1 & 0x7F)
		if length == 126 {
			var ext [2]byte
			if _, err := io.ReadFull(wc.br, ext[:]); err != nil {
				return "", err
			}
			length = uint64(binary.BigEndian.Uint16(ext[:]))
		} else if length == 127 {
			var ext [8]byte
			if _, err := io.ReadFull(wc.br, ext[:]); err != nil {
				return "", err
			}
			length = binary.BigEndian.Uint64(ext[:])
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(wc.br, mask[:]); err != nil {
				return "", err
			}
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(wc.br, payload); err != nil {
			return "", err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		if opcode == 0x8 { // Close frame
			return "", io.EOF
		}
		if opcode == 0x9 { // Ping -> Pong
			continue
		}
		if opcode == 0x1 || opcode == 0x2 {
			return string(payload), nil
		}
	}
}

func (s *Server) handleEventsWS(w http.ResponseWriter, r *http.Request) {
	wc, err := upgradeWebSocket(w, r)
	if err != nil {
		return
	}
	defer wc.Close()

	ch, cancel := s.webhooks.Watch()
	defer cancel()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			b, _ := json.Marshal(ev)
			if err := wc.WriteText(string(b)); err != nil {
				return
			}
		case <-ticker.C:
			if err := wc.WriteText(`{"type":"ping"}`); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleSandboxLogsWS(w http.ResponseWriter, r *http.Request) {
	wc, err := upgradeWebSocket(w, r)
	if err != nil {
		return
	}
	defer wc.Close()

	filterID := r.URL.Query().Get("sandbox_id")
	ch, cancel := s.webhooks.Watch()
	defer cancel()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if filterID != "" && ev.SandboxID != filterID {
				continue
			}
			b, _ := json.Marshal(ev)
			if err := wc.WriteText(string(b)); err != nil {
				return
			}
		case <-ticker.C:
			if err := wc.WriteText(`{"type":"ping"}`); err != nil {
				return
			}
		}
	}
}

func parseTTYResize(msg string) (int, int, bool) {
	trimmed := strings.TrimSpace(msg)
	if !strings.HasPrefix(trimmed, "{") {
		return 0, 0, false
	}
	var ctrl struct {
		Type string `json:"type"`
		Cols int    `json:"cols"`
		Rows int    `json:"rows"`
	}
	if err := json.Unmarshal([]byte(trimmed), &ctrl); err != nil || ctrl.Type != "resize" {
		return 0, 0, false
	}
	if ctrl.Cols <= 0 {
		ctrl.Cols = 120
	}
	if ctrl.Rows <= 0 {
		ctrl.Rows = 32
	}
	return ctrl.Cols, ctrl.Rows, true
}

type wsWriter struct {
	wc *wsConn
}

func (w *wsWriter) Write(p []byte) (int, error) {
	if err := w.wc.WriteText(string(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *Server) handleTTY(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.mgr.Get(id); err != nil {
		writeMappedError(w, err)
		return
	}
	wc, err := upgradeWebSocket(w, r)
	if err != nil {
		return
	}
	defer wc.Close()

	_ = wc.WriteText("CellBox interactive shell connected (" + id + "). Type commands and press Enter.\n$ ")
	outW := &wsWriter{wc: wc}
	ttyEnv := map[string]string{"TERM": "xterm-256color", "COLUMNS": "120", "LINES": "32"}
	for {
		line, err := wc.ReadText()
		if err != nil {
			return
		}
		if cols, rows, ok := parseTTYResize(line); ok {
			ttyEnv["COLUMNS"] = strconv.Itoa(cols)
			ttyEnv["LINES"] = strconv.Itoa(rows)
			continue
		}
		cmd := strings.TrimSpace(line)
		if cmd == "" {
			_ = wc.WriteText("$ ")
			continue
		}
		if cmd == "exit" {
			_ = wc.WriteText("bye\n")
			return
		}
		code, execErr := s.mgr.ExecStream(r.Context(), id, sandbox.ExecRequest{Shell: cmd, Env: ttyEnv}, outW, outW)
		if execErr != nil {
			_ = wc.WriteText("[error] " + execErr.Error() + "\n$ ")
			continue
		}
		if code != 0 {
			_ = wc.WriteText("[exit " + itoa(code) + "]\n$ ")
		} else {
			_ = wc.WriteText("$ ")
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
