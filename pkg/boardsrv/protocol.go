// Package boardsrv is an open, self-hosted single-writer broadcast-read
// board server. Clients connect over TCP (or the same port's WebSocket),
// join a room, write only their own board, and receive everyone else's.
//
// Line protocol (one UTF-8 command per LF-terminated line):
//
//	JOIN <room> <clientID> writer|viewer [token]
//	OK frame_len=<n> max_members=<m> members=<k> you=<id> room=<room>
//	SET <base64>            (writer; empty payload clears the board)
//	BOARD <id> <rev> <base64>
//	GONE <id>
//	INFO members=<k> max_members=<m>
//	ERR FULL|BADFRAME|BADJOIN|BADTOKEN|NOTWRITER|UNKNOWN|...
//
// The optional JOIN token is a server admission secret (not the room
// encryption key). Room keys stay client-side only.
//
// A writer occupies one room slot (max_members). A viewer is a read-only
// observer (the board-display page) and does not count toward the cap.
// Chat clients — the Android app and the web chat page — join as writers
// and use the same engine/crypto/framing on top of this carrier.
package boardsrv

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

const (
	DefaultAddr       = "0.0.0.0:7480"
	DefaultPort       = 7480
	DefaultFrameLen   = 32
	DefaultMaxMembers = 16
	MinFrameLen       = 14
	MaxFrameLen       = 4096

	maxIDLen        = 64
	maxRoomLen      = 64
	maxJoinTokenLen = 128
	maxLineBytes    = 16 * 1024
)

const (
	cmdJoin  = "JOIN"
	cmdSet   = "SET"
	cmdOK    = "OK"
	cmdErr   = "ERR"
	cmdBoard = "BOARD"
	cmdGone  = "GONE"
	cmdInfo  = "INFO"
)

// Role is how a connection participates in a room.
type Role string

const (
	RoleWriter Role = "writer"
	RoleViewer Role = "viewer"
)

// Hello is the server handshake returned after a successful JOIN.
type Hello struct {
	FrameLen   int
	MaxMembers int
	Members    int
	You        string
	Room       string
}

func encodePayload(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(b)
}

func decodePayload(s string, max int) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("boardsrv: bad payload encoding: %w", err)
	}
	if max > 0 && len(raw) > max {
		return nil, fmt.Errorf("boardsrv: payload length %d exceeds %d", len(raw), max)
	}
	return raw, nil
}

func formatJoin(room, id string, role Role, token string) string {
	if role == "" {
		role = RoleWriter
	}
	line := cmdJoin + " " + room + " " + id + " " + string(role)
	if token != "" {
		line += " " + token
	}
	return line
}

func formatOK(h Hello) string {
	return fmt.Sprintf("%s frame_len=%d max_members=%d members=%d you=%s room=%s",
		cmdOK, h.FrameLen, h.MaxMembers, h.Members, h.You, h.Room)
}

func formatSet(payload []byte) string {
	enc := encodePayload(payload)
	if enc == "" {
		return cmdSet
	}
	return cmdSet + " " + enc
}

func formatBoard(id string, rev uint64, payload []byte) string {
	enc := encodePayload(payload)
	if enc == "" {
		enc = "-"
	}
	return fmt.Sprintf("%s %s %d %s", cmdBoard, id, rev, enc)
}

func formatGone(id string) string {
	return cmdGone + " " + id
}

func formatInfo(members, maxMembers int) string {
	return fmt.Sprintf("%s members=%d max_members=%d", cmdInfo, members, maxMembers)
}

func formatErr(code string) string {
	return cmdErr + " " + code
}

func parseJoin(rest string) (room, id string, role Role, token string, err error) {
	fields := strings.Fields(rest)
	if len(fields) < 2 || len(fields) > 4 {
		return "", "", "", "", fmt.Errorf("JOIN needs <room> <clientID> [writer|viewer] [token]")
	}
	room, id = fields[0], fields[1]
	role = RoleWriter
	if len(fields) >= 3 {
		switch Role(strings.ToLower(fields[2])) {
		case RoleWriter:
			role = RoleWriter
		case RoleViewer:
			role = RoleViewer
		default:
			// Backward-compatible: third field may be a token when role is omitted.
			if len(fields) == 3 {
				token = fields[2]
			} else {
				return "", "", "", "", fmt.Errorf("JOIN role must be writer or viewer")
			}
		}
	}
	if len(fields) == 4 {
		token = fields[3]
	}
	if err := validateToken("room", room, maxRoomLen); err != nil {
		return "", "", "", "", err
	}
	if err := validateToken("clientID", id, maxIDLen); err != nil {
		return "", "", "", "", err
	}
	if token != "" {
		if err := validateJoinToken(token); err != nil {
			return "", "", "", "", err
		}
	}
	return room, id, role, token, nil
}

func validateJoinToken(s string) error {
	if len(s) > maxJoinTokenLen {
		return fmt.Errorf("join token too long")
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' || r == ':' || r == '+' || r == '/' || r == '=' {
			continue
		}
		return fmt.Errorf("invalid join token")
	}
	return nil
}

func parseOK(rest string) (Hello, error) {
	vals, err := parseKV(rest)
	if err != nil {
		return Hello{}, err
	}
	h := Hello{
		You:  vals["you"],
		Room: vals["room"],
	}
	h.FrameLen, err = atoi(vals["frame_len"])
	if err != nil {
		return Hello{}, fmt.Errorf("OK missing frame_len")
	}
	h.MaxMembers, _ = atoi(vals["max_members"])
	h.Members, _ = atoi(vals["members"])
	return h, nil
}

func parseBoardLine(rest string) (id string, rev uint64, payload []byte, err error) {
	fields := strings.SplitN(strings.TrimSpace(rest), " ", 3)
	if len(fields) < 3 {
		return "", 0, nil, fmt.Errorf("bad BOARD")
	}
	id = fields[0]
	n, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return "", 0, nil, fmt.Errorf("bad BOARD rev")
	}
	raw := fields[2]
	if raw == "-" {
		return id, n, nil, nil
	}
	payload, err = decodePayload(raw, MaxFrameLen)
	if err != nil {
		return "", 0, nil, err
	}
	return id, n, payload, nil
}

func parseKV(s string) (map[string]string, error) {
	out := make(map[string]string)
	for _, f := range strings.Fields(s) {
		k, v, ok := strings.Cut(f, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("bad key=value %q", f)
		}
		out[k] = v
	}
	return out, nil
}

func atoi(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	return strconv.Atoi(s)
}

func validateToken(kind, s string, max int) error {
	if s == "" {
		return fmt.Errorf("empty %s", kind)
	}
	if len(s) > max {
		return fmt.Errorf("%s too long", kind)
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' || r == ':' {
			continue
		}
		return fmt.Errorf("invalid %s %q", kind, s)
	}
	return nil
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
