package webhooks

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

type watchedDirectory struct {
	integration identity.Integration
	info        os.FileInfo
}

type fileMonitor struct {
	watcher     *fsnotify.Watcher
	home        string
	directories map[string]watchedDirectory
	resetNeeded bool
	generation  uint64
}

func newFileMonitor(home string) (*fileMonitor, error) {
	watcher, err := fsnotify.NewBufferedWatcher(256)
	if err != nil {
		return nil, err
	}
	return &fileMonitor{watcher: watcher, home: home, directories: map[string]watchedDirectory{}, generation: 1}, nil
}

func (m *fileMonitor) Close() error { return m.watcher.Close() }

// refresh also repairs watches whose directory was replaced at the same path.
func (m *fileMonitor) refresh(active map[identity.Integration]bool) map[identity.Integration]error {
	wanted := map[string]watchedDirectory{}
	failures := map[identity.Integration]error{}
	for integration, enabled := range active {
		if !enabled {
			continue
		}
		dirs, err := sourceDirectories(m.home, integration)
		if err != nil {
			failures[integration] = err
		}
		for path, info := range dirs {
			wanted[path] = watchedDirectory{integration: integration, info: info}
		}
	}
	for path, current := range m.directories {
		next, exists := wanted[path]
		if !exists || !os.SameFile(current.info, next.info) {
			m.resetNeeded = true
			break
		}
	}
	if m.resetNeeded {
		if err := m.reset(); err != nil {
			for integration, enabled := range active {
				if enabled {
					failures[integration] = err
				}
			}
			return failures
		}
	}
	for path, next := range wanted {
		if _, exists := m.directories[path]; exists {
			continue
		}
		if err := m.watcher.Add(path); err != nil {
			failures[next.integration] = err
			continue
		}
		m.directories[path] = next
	}
	return failures
}

func (m *fileMonitor) reset() error {
	watcher, err := fsnotify.NewBufferedWatcher(256)
	if err != nil {
		return err
	}
	// kqueue may retain child descriptors after a parent-directory rename.
	// Recreate the watcher so files at the old paths cannot keep stale watches.
	err = m.watcher.Close()
	m.watcher = watcher
	m.directories = map[string]watchedDirectory{}
	m.resetNeeded = false
	m.generation++
	return err
}

var errWatchDirectory = errors.New("source directory is unavailable")

func sourceDirectories(home string, integration identity.Integration) (map[string]os.FileInfo, error) {
	dirs := map[string]os.FileInfo{}
	add := func(path string) error {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errWatchDirectory
		}
		dirs[path] = info
		return nil
	}
	if integration == identity.Messages {
		return dirs, add(filepath.Join(home, "Library", "Messages"))
	}
	if integration == identity.WhatsApp {
		return dirs, add(whatsappContainer(home))
	}
	if integration != identity.Mail {
		return dirs, errWatchDirectory
	}
	root := filepath.Join(home, "Library", "Mail")
	if err := add(root); err != nil {
		return dirs, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return dirs, err
	}
	var failure error
	for _, entry := range entries {
		if !mailVersionDirectory(entry.Name()) {
			continue
		}
		version := filepath.Join(root, entry.Name())
		if err := add(version); err != nil {
			failure = err
			continue
		}
		if err := add(filepath.Join(version, "MailData")); err != nil && !errors.Is(err, os.ErrNotExist) {
			failure = err
		}
	}
	return dirs, failure
}

func mailVersionDirectory(name string) bool {
	if !strings.HasPrefix(name, "V") {
		return false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(name, "V"))
	return err == nil && n >= 0
}

// sourceEvent filters out shared-memory writes and unrelated app files. A
// notification is only a hint; the read-only scanner determines what committed.
func (m *fileMonitor) sourceEvent(event fsnotify.Event) (identity.Integration, bool) {
	if !event.Has(fsnotify.Create | fsnotify.Write | fsnotify.Remove | fsnotify.Rename) {
		return "", false
	}
	name := filepath.Clean(event.Name)
	structural := event.Has(fsnotify.Create | fsnotify.Remove | fsnotify.Rename)
	if event.Has(fsnotify.Remove | fsnotify.Rename) {
		if _, watched := m.directories[name]; watched {
			m.resetNeeded = true
		}
	}
	messages := filepath.Join(m.home, "Library", "Messages")
	if name == messages {
		return identity.Messages, structural
	}
	if name == filepath.Join(messages, "chat.db") || name == filepath.Join(messages, "chat.db-wal") {
		return identity.Messages, true
	}
	whatsapp := whatsappContainer(m.home)
	if name == whatsapp {
		return identity.WhatsApp, structural
	}
	if name == filepath.Join(whatsapp, "ChatStorage.sqlite") || name == filepath.Join(whatsapp, "ChatStorage.sqlite-wal") {
		return identity.WhatsApp, true
	}
	mail := filepath.Join(m.home, "Library", "Mail")
	relative, err := filepath.Rel(mail, name)
	if err != nil {
		return "", false
	}
	if relative == "." {
		return identity.Mail, structural
	}
	parts := strings.Split(relative, string(filepath.Separator))
	if len(parts) == 0 || !mailVersionDirectory(parts[0]) {
		return "", false
	}
	if len(parts) == 1 {
		return identity.Mail, structural
	}
	if parts[1] != "MailData" {
		return "", false
	}
	if len(parts) == 2 {
		return identity.Mail, structural
	}
	return identity.Mail, len(parts) == 3 && (parts[2] == "Envelope Index" || parts[2] == "Envelope Index-wal")
}

func monitorErrorCode(err error) string {
	switch {
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	case errors.Is(err, os.ErrNotExist), errors.Is(err, errWatchDirectory):
		return "directory_unavailable"
	case errors.Is(err, fsnotify.ErrEventOverflow):
		return "event_overflow"
	case errors.Is(err, fsnotify.ErrClosed):
		return "watcher_closed"
	default:
		return "watch_failed"
	}
}

func (s *Service) monitorSources() map[identity.Integration]bool {
	active := map[identity.Integration]bool{}
	for _, integration := range sourceIntegrations {
		active[integration] = s.sealer != nil && s.sealer.Unlocked() && len(s.activeSubscriptions(integration)) > 0
	}
	return active
}

func (s *Service) setMonitorStatus(integration identity.Integration, monitoring bool, code string) {
	s.mu.Lock()
	rt := s.sources[integration]
	previous := rt.watchError
	rt.monitoring, rt.watchError = monitoring, code
	s.mu.Unlock()
	if code != "" && code != previous {
		s.logf("webhooks: %s: file monitoring unavailable (%s); polling continues", integration, code)
	} else if monitoring && previous != "" {
		s.logf("webhooks: %s: file monitoring recovered", integration)
	}
}

func (s *Service) closeMonitor(monitor *fileMonitor) {
	if monitor != nil {
		if err := monitor.Close(); err != nil {
			s.logf("webhooks: closing file monitoring failed")
		}
	}
}

func (s *Service) refreshMonitor(monitor *fileMonitor, retryAt time.Time) (*fileMonitor, time.Time) {
	active := s.monitorSources()
	for integration, enabled := range active {
		if !enabled || s.watchHome == "" {
			s.setMonitorStatus(integration, false, "")
		}
	}
	anyActive := false
	for _, enabled := range active {
		anyActive = anyActive || enabled
	}
	if s.watchHome == "" || !anyActive {
		s.closeMonitor(monitor)
		return nil, time.Time{}
	}
	if monitor == nil {
		if time.Now().Before(retryAt) {
			return nil, retryAt
		}
		var err error
		monitor, err = s.newMonitor(s.watchHome)
		if err != nil {
			for integration, enabled := range active {
				if enabled {
					s.setMonitorStatus(integration, false, monitorErrorCode(err))
				}
			}
			return nil, time.Now().Add(defaultPollInterval)
		}
	}
	failures := monitor.refresh(active)
	for integration, enabled := range active {
		if !enabled {
			continue
		}
		if err := failures[integration]; err != nil {
			s.setMonitorStatus(integration, false, monitorErrorCode(err))
		} else {
			s.setMonitorStatus(integration, true, "")
		}
	}
	return monitor, time.Time{}
}
