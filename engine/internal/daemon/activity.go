package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

const (
	auditRetention   = 30 * 24 * time.Hour
	recentAuditLimit = 500
	auditFilePrefix  = "audit-"
)

// ClientActivity is the most recent use of a client credential.
type ClientActivity struct {
	LastUsedAt time.Time `json:"last_used_at"`
	Via        string    `json:"via"`
}

// AuditEntry is operational metadata for one tool execution. It never holds
// arguments, results, or message content.
type AuditEntry struct {
	Time time.Time `json:"time"`
	tools.AuditRecord
}

// activity tracks client use and keeps a bounded local audit log.
type activity struct {
	mu      sync.Mutex
	dir     string
	path    string
	now     func() time.Time
	last    map[string]ClientActivity
	dirty   bool
	recent  []AuditEntry
	file    *os.File
	fileDay string
}

func openActivity(supportDir string, now func() time.Time) (*activity, error) {
	dir := filepath.Join(supportDir, "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	a := &activity{dir: dir, path: filepath.Join(supportDir, "activity.json"), now: now, last: map[string]ClientActivity{}}
	if data, err := os.ReadFile(a.path); err == nil {
		_ = json.Unmarshal(data, &a.last)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	a.prune()
	return a, nil
}

func (a *activity) touch(clientID, via string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.last[clientID] = ClientActivity{LastUsedAt: a.now().UTC(), Via: via}
	a.dirty = true
}

func (a *activity) lastUse(clientID string) (ClientActivity, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	value, ok := a.last[clientID]
	return value, ok
}

func (a *activity) forget(clientID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.last, clientID)
	a.dirty = true
}

func (a *activity) record(record tools.AuditRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := AuditEntry{Time: a.now().UTC(), AuditRecord: record}
	a.recent = append(a.recent, entry)
	if len(a.recent) > recentAuditLimit {
		a.recent = append([]AuditEntry(nil), a.recent[len(a.recent)-recentAuditLimit:]...)
	}
	day := entry.Time.Format("2006-01-02")
	if a.file == nil || a.fileDay != day {
		if a.file != nil {
			a.file.Close()
		}
		a.file, _ = os.OpenFile(filepath.Join(a.dir, auditFilePrefix+day+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		a.fileDay = day
	}
	if a.file != nil {
		if line, err := json.Marshal(entry); err == nil {
			_, _ = a.file.Write(append(line, '\n'))
		}
	}
}

func (a *activity) recentEntries(limit int, clientID string) []AuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]AuditEntry, 0, min(limit, len(a.recent)))
	for i := len(a.recent) - 1; i >= 0 && len(out) < limit; i-- {
		if clientID == "" || a.recent[i].ClientID == clientID {
			out = append(out, a.recent[i])
		}
	}
	return out
}

// flush persists last-use times when they changed.
func (a *activity) flush() {
	a.mu.Lock()
	if !a.dirty {
		a.mu.Unlock()
		return
	}
	snapshot := make(map[string]ClientActivity, len(a.last))
	for k, v := range a.last {
		snapshot[k] = v
	}
	a.dirty = false
	a.mu.Unlock()
	if err := writePrivateJSON(a.path, snapshot); err != nil {
		a.mu.Lock()
		a.dirty = true
		a.mu.Unlock()
	}
}

// prune deletes audit files older than the retention period.
func (a *activity) prune() {
	entries, err := os.ReadDir(a.dir)
	if err != nil {
		return
	}
	cutoff := a.now().Add(-auditRetention).UTC().Format("2006-01-02")
	names := []string{}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, auditFilePrefix) && strings.HasSuffix(name, ".jsonl") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		day := strings.TrimSuffix(strings.TrimPrefix(name, auditFilePrefix), ".jsonl")
		if day < cutoff {
			_ = os.Remove(filepath.Join(a.dir, name))
		}
	}
}

// clearAudit deletes the audit history on owner request.
func (a *activity) clearAudit() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recent = nil
	if a.file != nil {
		a.file.Close()
		a.file = nil
	}
	entries, err := os.ReadDir(a.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), auditFilePrefix) {
			if err := os.Remove(filepath.Join(a.dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *activity) close() {
	a.flush()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file != nil {
		a.file.Close()
		a.file = nil
	}
}
