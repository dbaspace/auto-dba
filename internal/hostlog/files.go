package hostlog

import (
	"io"
	"time"
)

// Snapshot identifies a producer-sealed, read-only generation. Blocks MUST
// start and end on whole event boundaries. The producer is responsible for
// certifying the time bounds before publishing the snapshot atomically.
type Snapshot struct {
	Device     uint64 `json:"device"`
	Inode      uint64 `json:"inode"`
	Size       int64  `json:"size"`
	ModifiedNS int64  `json:"modified_ns"`
}
type Segment struct {
	Window
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}
type Index struct {
	Snapshot
	Segments []Segment `json:"segments"`
}
type FileRule struct {
	directory string
	Entry
	Format    string  `json:"format"`
	Zone      string  `json:"timezone"`
	Owner     *uint32 `json:"owner_uid"`
	IndexName string  `json:"index,omitempty"`
	Inline    *Index  `json:"inline,omitempty"`
}
type opened interface {
	io.ReaderAt
	io.Closer
	snapshot() (Snapshot, error)
}
type directory interface {
	open(string, uint32) (opened, error)
	io.Closer
}
type Source struct {
	Target
	Tenant  string     `json:"tenant_id"`
	Expires time.Time  `json:"expires"`
	Files   []FileRule `json:"files"`
}
type AgentConfig struct {
	Version    int          `json:"version"`
	Listen     string       `json:"listen"`
	TLS        Certificates `json:"tls"`
	Controller string       `json:"controller"`
	HealthFile string       `json:"health_file"`
	Thresholds Thresholds   `json:"thresholds"`
	Parallel   int          `json:"parallel"`
	Sources    []Source     `json:"sources"`
}
