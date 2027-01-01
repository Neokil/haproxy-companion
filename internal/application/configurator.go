package application

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/Neokil/haproxy-companion/internal/domain/config"
)

// Revision is a configuration and the version to base changes on.
type Revision struct {
	Content string `json:"content"`
	Version string `json:"version"`
}

// ConfigStore gives access to the live HAProxy configuration. Its errors wrap
// config.ErrConflict, ErrRejected, ErrInvalid or ErrRollback where they apply.
type ConfigStore interface {
	Load(ctx context.Context) (Revision, error)
	// Check lets HAProxy validate a configuration and returns its output.
	Check(ctx context.Context, content string) (string, error)
	// Apply validates, backs up, replaces and reloads, and undoes all of it if
	// HAProxy does not come back.
	Apply(ctx context.Context, content, baseVersion string) (Revision, error)
	Backups(ctx context.Context) ([]string, error)
	Backup(ctx context.Context, name string) (string, error)
}

// Configurator edits drafts and applies them. Drafts live with the caller.
type Configurator struct{ ConfigStore }

// Identity is a signed-in person.
type Identity struct {
	Name   string
	Groups []string
}

// AdminPolicy names the group whose members may configure HAProxy.
type AdminPolicy string

// Allows compares without case: Pocket ID derives a lower case group name from
// the friendly name that people see.
func (p AdminPolicy) Allows(who Identity) bool {
	for _, g := range who.Groups {
		if p != "" && strings.EqualFold(g, string(p)) {
			return true
		}
	}
	return false
}

// Edit is one change made with a form.
type Edit struct {
	Action   string         `json:"action"`
	Frontend string         `json:"frontend"`
	Line     int            `json:"line"`
	Hosts    []string       `json:"hosts"`
	Target   string         `json:"target"`
	Backend  config.Backend `json:"backend"`
}

// Draft is a configuration text with its structured view.
type Draft struct {
	Content  string          `json:"content"`
	Overview config.Overview `json:"overview"`
}

// Edit applies a change to a draft; without an action it only parses it.
func (c Configurator) Edit(content string, e Edit) (Draft, error) {
	doc, err := config.Parse(content)
	if err != nil {
		return Draft{}, err
	}
	switch e.Action {
	case "":
	case "addRule":
		err = doc.SaveRule(e.Frontend, -1, e.Hosts, e.Target)
	case "updateRule":
		if e.Line < 0 {
			return Draft{}, errors.New("invalid line")
		}
		err = doc.SaveRule(e.Frontend, e.Line, e.Hosts, e.Target)
	case "deleteRule":
		err = doc.DeleteRule(e.Frontend, e.Line)
	case "setDefault":
		err = doc.SetDefaultBackend(e.Frontend, e.Target)
	case "addBackend":
		err = doc.AddBackend(e.Backend)
	case "updateBackend":
		err = doc.UpdateBackend(e.Backend)
	case "deleteBackend":
		err = doc.DeleteBackend(e.Target)
	default:
		err = errors.New("unknown action")
	}
	if err != nil {
		return Draft{}, err
	}
	text := doc.String()
	// Parse again so that the overview has the line numbers of the new text.
	if doc, err = config.Parse(text); err != nil {
		return Draft{}, err
	}
	return Draft{text, doc.Overview()}, nil
}

// ApplyAs applies a draft and records who did it.
func (c Configurator) ApplyAs(ctx context.Context, who Identity, content, baseVersion string) (Revision, error) {
	rev, err := c.Apply(ctx, content, baseVersion)
	if err != nil {
		log.Printf("configuration change by %q failed: %v", who.Name, err)
	} else {
		log.Printf("configuration changed by %q", who.Name)
	}
	return rev, err
}
