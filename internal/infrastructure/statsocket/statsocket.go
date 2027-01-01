// Package statsocket reads statistics from HAProxy's runtime socket.
package statsocket

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/Neokil/haproxy-companion/internal/domain/traffic"
)

const maxResponse = 16 << 20

// Client samples HAProxy through the Unix socket at this path.
type Client string

// Sample reads one snapshot of all monitored backends.
func (c Client) Sample() (traffic.Snapshot, error) {
	raw, err := c.query("show info;show stat\n")
	if err != nil {
		return traffic.Snapshot{}, err
	}
	return Parse(raw)
}

// PID returns the ID of the process that currently answers on the socket.
func (c Client) PID() (string, error) {
	raw, err := c.query("show info\n")
	if err != nil {
		return "", err
	}
	return parsePID(raw)
}

func (c Client) query(command string) ([]byte, error) {
	conn, err := net.DialTimeout("unix", string(c), 3*time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, command); err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(conn, maxResponse))
	if err != nil {
		return nil, err
	}
	if len(raw) >= maxResponse {
		return nil, errors.New("HAProxy response exceeds limit")
	}
	if !bytes.HasSuffix(bytes.ReplaceAll(raw, []byte("\r"), nil), []byte("\n\n")) {
		return nil, errors.New("incomplete HAProxy response")
	}
	return raw, nil
}

func parsePID(raw []byte) (string, error) {
	for _, line := range strings.Split(string(raw), "\n") {
		if pid, ok := strings.CutPrefix(line, "Pid:"); ok && strings.TrimSpace(pid) != "" {
			return strings.TrimSpace(pid), nil
		}
	}
	return "", errors.New("HAProxy process ID missing from show info")
}

// Parse reads the combined output of "show info" and "show stat".
func Parse(raw []byte) (traffic.Snapshot, error) {
	out := traffic.Snapshot{Stats: map[string]traffic.Stat{}}
	i := bytes.Index(raw, []byte("# pxname,"))
	if i < 0 {
		return out, errors.New("HAProxy CSV header missing")
	}
	var err error
	if out.PID, err = parsePID(raw[:i]); err != nil {
		return out, err
	}
	r := csv.NewReader(bytes.NewReader(raw[i:]))
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return out, err
	}
	cols := map[string]int{}
	for j, key := range header {
		cols[strings.TrimSpace(strings.TrimPrefix(key, "#"))] = j
	}
	needed := 0
	for _, key := range []string{"pxname", "svname", "scur", "bin", "bout", "status"} {
		j, ok := cols[key]
		if !ok {
			return out, fmt.Errorf("HAProxy field %s missing", key)
		}
		needed = max(needed, j)
	}
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, err
		}
		if len(rec) <= cols["svname"] || rec[cols["svname"]] != "BACKEND" {
			continue
		}
		if len(rec) <= needed {
			return out, errors.New("truncated HAProxy backend row")
		}
		name := rec[cols["pxname"]]
		// Skip the monitoring endpoint and the deliberately rejecting backend.
		if name == "statistics" || name == "unknown" {
			continue
		}
		sessions, e1 := strconv.ParseUint(rec[cols["scur"]], 10, 32)
		in, e2 := strconv.ParseUint(rec[cols["bin"]], 10, 64)
		sent, e3 := strconv.ParseUint(rec[cols["bout"]], 10, 64)
		if err := errors.Join(e1, e2, e3); err != nil {
			return out, fmt.Errorf("invalid counters for %q: %w", name, err)
		}
		if name == "" || len(name) > 1024 {
			return out, errors.New("invalid backend name")
		}
		out.Stats[name] = traffic.Stat{Sessions: uint32(sessions), In: in, Out: sent, Status: rec[cols["status"]]}
	}
	if len(out.Stats) == 0 {
		return out, errors.New("no monitored HAProxy backends found")
	}
	return out, nil
}
