package app

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/venti-josh/xbloom-pollinator/internal/core"
	"github.com/venti-josh/xbloom-pollinator/internal/library"
	"github.com/venti-josh/xbloom-pollinator/internal/link"
)

const (
	stateFile = "state.json"
	// spareFile is never written: it stands for a state that cannot be saved.
	spareFile = "state-not-saved.json"
)

// openCore opens the core whatever is wrong with its state file, because the page
// is where the owner finds out, and Cancel is there too.
//
// The core sets aside a file that it can read but not understand. It gives up on
// one that it cannot set aside, such as one that belongs to another user. Then
// agents must not be able to brew, as the owner may have switched that off.
func openCore(data string, lib *library.Library, owner *link.Owner, clock link.Clock) (*core.Service, error) {
	path := filepath.Join(data, stateFile)
	svc, err := core.New(lib, owner, path, clock)
	if err == nil {
		return svc, nil
	}
	slog.Error("could not open the state", "reason", err)

	if err := replace(path); err != nil {
		slog.Error("could not move the state file aside", "reason", err)
	} else if svc, err := core.New(lib, owner, path, clock); err == nil {
		return svc, nil
	}

	// Nothing can be written here. The core says so on the page.
	svc, err = core.New(lib, owner, filepath.Join(data, spareFile), clock)
	if err != nil {
		return nil, fmt.Errorf("open the state: %w", err)
	}
	settings := svc.Settings()
	settings.AgentStartEnabled = false
	if err := svc.SetSettings(settings); err != nil {
		slog.Error("the settings cannot be saved", "reason", err)
	}
	return svc, nil
}

// replace moves the state file aside and puts a damaged one in its place, which
// the core knows how to take: it switches agents off, and says so. The new one is
// written first, so that only a power cut between the two renames can leave none.
func replace(path string) error {
	damaged := path + ".new"
	if err := os.WriteFile(damaged, []byte("moved aside\n"), 0o600); err != nil {
		return err
	}
	for i := 1; ; i++ {
		aside := fmt.Sprintf("%s.unreadable-%d", path, i)
		if _, err := os.Lstat(aside); err == nil {
			continue
		}
		if err := os.Rename(path, aside); err != nil {
			os.Remove(damaged)
			return err
		}
		return os.Rename(damaged, path)
	}
}
