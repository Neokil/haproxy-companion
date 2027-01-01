package main

import (
	"errors"
	"os"
	"time"

	"github.com/Neokil/haproxy-companion/internal/domain/traffic"
	"github.com/Neokil/haproxy-companion/internal/infrastructure/historyfile"
	"github.com/Neokil/haproxy-companion/internal/infrastructure/statsocket"
)

// selfTest is a quick check of a fresh build on the target machine, before the
// installer touches HAProxy. The full tests are run with "make test".
func selfTest() error {
	snap, err := statsocket.Parse([]byte("Pid: 1\n\n# pxname,svname,scur,bin,bout,status,\nweb,FRONTEND,9,9,9,OPEN,\nweb,BACKEND,2,100,200,UP,\n\n"))
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "haproxy-companion-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	repo, err := historyfile.Open(dir)
	if err != nil {
		return err
	}
	now := time.Now()
	h := traffic.NewHistory()
	h.Observe(now, snap)
	if err := repo.Append(*h.Flush()); err != nil {
		return err
	}
	loaded := traffic.NewHistory()
	if err := repo.Load(0, loaded.Restore); err != nil {
		return err
	}
	if r := loaded.Report("1h", now); len(r.Routes) != 1 || r.Routes[0].Peak != 2 {
		return errors.New("self-test failed: history was not restored")
	}
	return nil
}
