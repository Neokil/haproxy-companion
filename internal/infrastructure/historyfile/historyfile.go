// Package historyfile stores traffic history in one append-only file per UTC
// day. The format is the one of the original haproxy-dashboard:
//
//	frame   = length uint32, crc32 uint32, payload
//	payload = minute int64, count uint32, count * metric
//	metric  = name length uint16, name, up uint64, down uint64, peak uint32
//
// All numbers are little endian.
package historyfile

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Neokil/haproxy-companion/internal/domain/traffic"
)

const maxFrame = 1 << 20

var errIncomplete = errors.New("incomplete tail")

// Repository is a directory with history files.
type Repository struct{ dir string }

func Open(dir string) (*Repository, error) {
	return &Repository{dir}, os.MkdirAll(dir, 0o700)
}

func (r *Repository) file(minute int64) string {
	return filepath.Join(r.dir, time.Unix(minute*60, 0).UTC().Format(time.DateOnly)+".bin")
}

// files returns the history files in date order, and the minute each one ends.
func (r *Repository) files() (paths []string, ends map[string]int64, err error) {
	all, err := filepath.Glob(filepath.Join(r.dir, "????-??-??.bin"))
	ends = map[string]int64{}
	for _, path := range all {
		day, e := time.Parse(time.DateOnly, strings.TrimSuffix(filepath.Base(path), ".bin"))
		if e == nil {
			paths = append(paths, path)
			ends[path] = day.Unix()/60 + 1440
		}
	}
	sort.Strings(paths)
	return paths, ends, err
}

// Load passes every frame since cutoff to add. A tail that was cut off by a
// crash is removed; any other damage is an error.
func (r *Repository) Load(cutoff int64, add func(traffic.Frame)) error {
	return r.load(cutoff, true, add)
}

func (r *Repository) load(cutoff int64, repair bool, add func(traffic.Frame)) error {
	paths, ends, err := r.files()
	if err != nil {
		return err
	}
	for _, path := range paths {
		if ends[path] <= cutoff {
			continue
		}
		valid, err := readFile(path, func(f traffic.Frame) {
			if f.Minute >= cutoff {
				add(f)
			}
		})
		if errors.Is(err, errIncomplete) {
			log.Printf("ignoring incomplete tail of %s", path)
			err = nil
			if repair {
				err = os.Truncate(path, valid)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func readFile(path string, add func(traffic.Frame)) (valid int64, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for rest := raw; len(rest) > 0; {
		if len(rest) < 8 {
			return valid, errIncomplete
		}
		n := binary.LittleEndian.Uint32(rest)
		if n < 12 || n > maxFrame {
			return valid, fmt.Errorf("invalid history frame at byte %d in %s", valid, path)
		}
		if len(rest) < int(8+n) {
			return valid, errIncomplete
		}
		payload := rest[8 : 8+n]
		if crc32.ChecksumIEEE(payload) != binary.LittleEndian.Uint32(rest[4:]) {
			return valid, fmt.Errorf("history checksum mismatch at byte %d in %s", valid, path)
		}
		f, err := decode(payload)
		if err != nil {
			return valid, fmt.Errorf("%w at byte %d in %s", err, valid, path)
		}
		add(f)
		valid += int64(8 + n)
		rest = rest[8+n:]
	}
	return valid, nil
}

func decode(payload []byte) (traffic.Frame, error) {
	r := bytes.NewReader(payload)
	var head struct {
		Minute int64
		Count  uint32
	}
	if binary.Read(r, binary.LittleEndian, &head) != nil || head.Count > 10000 {
		return traffic.Frame{}, errors.New("invalid history frame")
	}
	f := traffic.Frame{Minute: head.Minute, Metrics: make(map[string]traffic.Metric, head.Count)}
	for range head.Count {
		var size uint16
		if binary.Read(r, binary.LittleEndian, &size) != nil || size == 0 || size > 1024 {
			return f, errors.New("invalid history name size")
		}
		name := make([]byte, size)
		var m traffic.Metric
		if _, err := io.ReadFull(r, name); err != nil {
			return f, errors.New("incomplete history name")
		}
		if binary.Read(r, binary.LittleEndian, &m) != nil {
			return f, errors.New("incomplete history metric")
		}
		f.Metrics[string(name)] = m
	}
	if r.Len() != 0 {
		return f, errors.New("unexpected history bytes")
	}
	return f, nil
}

func encode(f traffic.Frame) ([]byte, error) {
	le := binary.LittleEndian
	payload := le.AppendUint64(nil, uint64(f.Minute))
	payload = le.AppendUint32(payload, uint32(len(f.Metrics)))
	for name, m := range f.Metrics {
		if len(name) == 0 || len(name) > 1024 {
			return nil, errors.New("invalid backend name")
		}
		payload = le.AppendUint16(payload, uint16(len(name)))
		payload = append(payload, name...)
		payload = le.AppendUint64(payload, m.Up)
		payload = le.AppendUint64(payload, m.Down)
		payload = le.AppendUint32(payload, m.Peak)
	}
	if len(payload) > maxFrame {
		return nil, errors.New("history frame too large")
	}
	out := le.AppendUint32(nil, uint32(len(payload)))
	out = le.AppendUint32(out, crc32.ChecksumIEEE(payload))
	return append(out, payload...), nil
}

// Append durably stores one frame, or leaves the file as it was.
func (r *Repository) Append(frame traffic.Frame) error {
	b, err := encode(frame)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(r.file(frame.Minute), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	start, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if err != nil {
		_ = f.Truncate(start)
	}
	return err
}

// Prune deletes files that only hold data from before cutoff.
func (r *Repository) Prune(cutoff int64) error {
	paths, ends, err := r.files()
	for _, path := range paths {
		if ends[path] <= cutoff {
			err = errors.Join(err, os.Remove(path))
		}
	}
	return err
}

// Import merges the history in another directory into this one without changing
// the source. Minutes recorded by both sides are not counted twice, so it is
// safe to repeat. No service may be writing to either directory.
func (r *Repository) Import(source string, cutoff int64) (minutes int, err error) {
	if _, err := os.Stat(source); err != nil {
		return 0, err
	}
	merged := map[int64]map[string]traffic.Metric{}
	for _, dir := range []string{source, r.dir} {
		// Frames of the same minute within one directory are consecutive samples.
		own := map[int64]map[string]traffic.Metric{}
		err := (&Repository{dir}).load(cutoff, false, func(f traffic.Frame) {
			if own[f.Minute] == nil {
				own[f.Minute] = map[string]traffic.Metric{}
			}
			for name, m := range f.Metrics {
				own[f.Minute][name] = own[f.Minute][name].Add(m)
			}
		})
		if err != nil {
			return 0, err
		}
		for minute, metrics := range own {
			if merged[minute] == nil {
				merged[minute] = map[string]traffic.Metric{}
			}
			for name, m := range metrics {
				merged[minute][name] = merged[minute][name].Overlay(m)
			}
		}
	}
	order := make([]int64, 0, len(merged))
	for minute := range merged {
		order = append(order, minute)
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	days := map[string][]byte{}
	for _, minute := range order {
		b, err := encode(traffic.Frame{Minute: minute, Metrics: merged[minute]})
		if err != nil {
			return 0, err
		}
		days[r.file(minute)] = append(days[r.file(minute)], b...)
	}
	for path, content := range days {
		if err := replaceFile(path, content); err != nil {
			return 0, err
		}
	}
	return len(order), nil
}

func replaceFile(path string, content []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "import-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(content)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
