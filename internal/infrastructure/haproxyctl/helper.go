package haproxyctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/Neokil/haproxy-companion/internal/application"
	"github.com/Neokil/haproxy-companion/internal/domain/config"
)

// The helper reads one request from stdin and writes one response to stdout.
type request struct {
	Op      string `json:"op"`
	Content string `json:"content,omitempty"`
	Base    string `json:"base,omitempty"`
	Name    string `json:"name,omitempty"`
}

type response struct {
	Revision application.Revision `json:"revision"`
	Text     string               `json:"text,omitempty"`
	Names    []string             `json:"names,omitempty"`
	Kind     string               `json:"kind,omitempty"`
	Error    string               `json:"error,omitempty"`
}

const maxMessage = 8 * config.MaxSize // JSON escaping can grow the text

var errorKinds = map[string]error{
	"conflict": config.ErrConflict,
	"rejected": config.ErrRejected,
	"invalid":  config.ErrInvalid,
	"rollback": config.ErrRollback,
}

// Serve handles one request from the unprivileged service.
func Serve(ctx context.Context, m application.ConfigStore, in io.Reader, out io.Writer) error {
	var q request
	var r response
	err := json.NewDecoder(io.LimitReader(in, maxMessage)).Decode(&q)
	if err == nil {
		switch q.Op {
		case "load":
			r.Revision, err = m.Load(ctx)
		case "check":
			r.Text, err = m.Check(ctx, q.Content)
		case "apply":
			r.Revision, err = m.Apply(ctx, q.Content, q.Base)
		case "backups":
			r.Names, err = m.Backups(ctx)
		case "backup":
			r.Text, err = m.Backup(ctx, q.Name)
		default:
			err = errors.New("unknown operation")
		}
	}
	if err != nil {
		r.Error = err.Error()
		for kind, target := range errorKinds {
			if errors.Is(err, target) {
				r.Kind = kind
			}
		}
	}
	return json.NewEncoder(out).Encode(r)
}

// Client implements application.ConfigStore by running the helper.
type Client []string

// remoteError keeps the helper's message while matching the domain error.
type remoteError struct {
	text string
	kind error
}

func (e remoteError) Error() string { return e.text }
func (e remoteError) Unwrap() error { return e.kind }

func (c Client) call(ctx context.Context, q request) (response, error) {
	var r response
	body, err := json.Marshal(q)
	if err != nil {
		return r, err
	}
	cmd := exec.CommandContext(ctx, c[0], c[1:]...)
	var out, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(body), &out, &stderr
	if err := cmd.Run(); err != nil {
		return r, fmt.Errorf("privileged helper failed: %w %s", err, strings.TrimSpace(stderr.String()))
	}
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		return r, fmt.Errorf("privileged helper: %w", err)
	}
	if r.Error != "" {
		return r, remoteError{r.Error, errorKinds[r.Kind]}
	}
	return r, nil
}

func (c Client) Load(ctx context.Context) (application.Revision, error) {
	r, err := c.call(ctx, request{Op: "load"})
	return r.Revision, err
}

func (c Client) Check(ctx context.Context, content string) (string, error) {
	r, err := c.call(ctx, request{Op: "check", Content: content})
	return r.Text, err
}

func (c Client) Apply(ctx context.Context, content, base string) (application.Revision, error) {
	r, err := c.call(ctx, request{Op: "apply", Content: content, Base: base})
	return r.Revision, err
}

func (c Client) Backups(ctx context.Context) ([]string, error) {
	r, err := c.call(ctx, request{Op: "backups"})
	return append([]string{}, r.Names...), err
}

func (c Client) Backup(ctx context.Context, name string) (string, error) {
	r, err := c.call(ctx, request{Op: "backup", Name: name})
	return r.Text, err
}
