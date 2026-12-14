// Package migrate implements cache directory migration: it moves a
// development tool's cache to another volume and leaves something behind
// (a symbolic link / directory junction, or the tool's own configuration)
// so the tool keeps working while the original partition regains space.
//
// Migration is the counterpart of cleaning: cleaning buys time, migration
// buys space for good. Every move is copy → verify → swap, so an
// interrupted migration never loses the cache.
package migrate

// Strategies describe how a migrated cache stays usable at its old path.
const (
	// StrategyLink moves the directory and leaves a symbolic link (Unix)
	// or a directory junction (Windows) at the original path.
	StrategyLink = "link"
	// StrategyDockerDataRoot rewrites Docker's daemon.json data-root and
	// restart the daemon (Linux only, requires root).
	StrategyDockerDataRoot = "dockerDataRoot"
	// StrategyManual cannot be automated on this platform; the UI shows
	// instructions instead.
	StrategyManual = "manual"
)

// Candidate statuses.
const (
	StatusReady    = "ready"    // a real directory, ready to migrate
	StatusMigrated = "migrated" // the path is already a link to another volume
	StatusBlocked  = "blocked"  // discovered but cannot be migrated right now
)

// Candidate is one migratable cache unit found on this machine.
type Candidate struct {
	ID          string `json:"id"`
	Tool        string `json:"tool"`
	ToolTitle   string `json:"toolTitle"`
	Category    string `json:"category"`
	Title       string `json:"title"`
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
	Size        int64  `json:"size"`
	Count       int64  `json:"count,omitempty"`
	// Subdir is the directory name created under the user supplied target
	// root, e.g. "go-build".
	Subdir     string `json:"subdir"`
	Strategy   string `json:"strategy"`
	Status     string `json:"status"`
	MigratedTo string `json:"migratedTo,omitempty"`
	// Recorded marks a migration this tool performed itself, which is a
	// precondition for the safe "move back" action.
	Recorded     bool   `json:"recorded,omitempty"`
	RequiresRoot bool   `json:"requiresRoot,omitempty"`
	Note         string `json:"note,omitempty"`
}

// Available reports whether the candidate can be migrated right now.
func (c *Candidate) Available() bool { return c != nil && c.Status == StatusReady }

// Result reports the outcome of migrating or reverting one candidate.
type Result struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	OK      bool   `json:"ok"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Bytes   int64  `json:"bytes"`
	Message string `json:"message"`
	// Recorded reports whether the ledger entry was written, i.e. whether
	// the reverse action is available.
	Recorded bool `json:"recorded,omitempty"`
}

// Summary aggregates a migration plan.
type Summary struct {
	Candidates int   `json:"candidates"`
	Migratable int   `json:"migratable"`
	Migrated   int   `json:"migrated"`
	TotalSize  int64 `json:"totalSize"`
}

// Event is one SSE notification sent while planning or migrating.
type Event struct {
	Type      string     `json:"type"` // progress | candidate | log | result | done
	Message   string     `json:"message,omitempty"`
	Candidate *Candidate `json:"candidate,omitempty"`
	Result    *Result    `json:"result,omitempty"`
	Summary   *Summary   `json:"summary,omitempty"`
}

// SummarizePlan aggregates candidate list statistics.
func SummarizePlan(cands []*Candidate) *Summary {
	s := &Summary{Candidates: len(cands)}
	for _, c := range cands {
		switch c.Status {
		case StatusReady:
			s.Migratable++
			s.TotalSize += c.Size
		case StatusMigrated:
			s.Migrated++
			s.TotalSize += c.Size
		}
	}
	return s
}
