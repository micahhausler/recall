// Package harness is what every coding agent's adapter shares: the Harness
// interface, the week's file selection, and archive reading. Each adapter
// is a sub-package, and package adapters opens one by its config name.
package harness

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
)

// Harness is one coding agent's chat history.
type Harness interface {
	// Name is the archive prefix ("claude"), so each agent's uploads land
	// beside the others'.
	Name() string
	// SourceDir is where the harness keeps transcripts on this machine.
	SourceDir() string
	// WeekFiles returns the paths a week's archive includes: every file under
	// SourceDir modified in [start, end), relative to SourceDir's parent, so
	// a tarball unpacks to recognizable paths like projects/....
	WeekFiles(start, end time.Time) ([]string, error)
	// Sessions lists this harness's transcript files on disk.
	Sessions() ([]SessionFile, error)
	// SessionID names the session a transcript path holds, on disk or inside
	// a week's archive; ok is false for a path that isn't a transcript.
	SessionID(path string) (id string, ok bool)
	// ReadSessionFile reads one transcript from disk into normalized events.
	ReadSessionFile(path, host string) ([]events.Event, error)
	// ReadSession parses one transcript stream, named session, into events.
	ReadSession(r io.Reader, session, host string) ([]events.Event, error)
	// Inventory lists the skills and slash commands the harness offers to a
	// session started in dir, as the harness itself reports them.
	Inventory(ctx context.Context, dir string) (Inventory, error)
	// ContextFiles lists the global context files this harness loads into
	// every session (CLAUDE.md, AGENTS.md, steering) that exist on disk.
	ContextFiles() []string
	// Memories lists the notes the harness's own memory has written on this
	// machine. A harness with no memory of its own returns none.
	Memories() ([]Memory, error)
}

// Inventory is what a harness offers in a directory: its skills and the
// slash commands it accepts (skills and built-ins).
type Inventory struct {
	Skills   []string
	Commands []string
}

// Memory is one note a harness's built-in memory wrote: something the agent
// decided to remember, kept on the machine that wrote it and reviewed by
// nobody. recall reads these as evidence and never writes them.
type Memory struct {
	// Path is the note's file, and Index the index file that should list
	// it, when the harness keeps one.
	Path, Index string
	// Project is the harness's name for the project the note belongs to,
	// and CWD the directory that project stands for, when a transcript
	// says.
	Project, CWD string
	// Name, Description, and Type come from the note's frontmatter; Type
	// is the harness's own kind, like feedback or project.
	Name, Description, Type string
	// Session is the session the note came from, when the note records it.
	Session string
	// Modified is when the note last changed.
	Modified time.Time
	// Body is the note's text after its frontmatter.
	Body string
}

// SessionMetadata recovers what a harness's transcripts don't carry from the
// metadata file archived beside them. A harness whose transcripts are
// self-contained doesn't implement it, and an archive written without the
// metadata just yields what the transcripts hold.
type SessionMetadata interface {
	// MetadataSession names the session a metadata path describes; ok is
	// false for a path that isn't session metadata.
	MetadataSession(path string) (id string, ok bool)
	// ReadSessionMetadata parses one metadata stream into the session's
	// working directory (empty when it doesn't say) and whether the session
	// is a sidechain such as a subagent.
	ReadSessionMetadata(r io.Reader) (cwd string, sidechain bool)
}

// BatchSessionMetadata recovers working directories for multiple sessions
// from one index archived beside the week's transcripts. A harness whose
// transcripts lack a working directory and keep it in a shared file outside
// SourceDir implements this so archive reads recover CWDs without carrying
// entries or fields from other weeks.
type BatchSessionMetadata interface {
	// BatchMetadataMember returns an archive member (name relative to
	// SourceDir's parent, and its bytes) containing only the working-directory
	// mapping for the given week's files, or ok=false when none is available.
	BatchMetadataMember(weekFiles []string) (name string, data []byte, ok bool)
	// IsBatchMetadata reports whether an archive member path is a batch
	// metadata index.
	IsBatchMetadata(path string) bool
	// ReadBatchMetadata parses a batch metadata stream into session id ->
	// working directory.
	ReadBatchMetadata(r io.Reader) map[string]string
}

// Factory opens a harness from its merged settings.
type Factory func(s config.HarnessSettings) (Harness, error)

// WalkFiles returns (path relative to root's parent, info) for every regular
// file under root, sorted; symlinks under root are skipped. A root that is
// itself a link to a directory is walked, under root's own name. A missing
// root is empty.
type FileInfo struct {
	Rel     string
	Size    int64
	ModTime time.Time
}

func WalkFiles(root string) ([]FileInfo, error) {
	// Callers join Rel to filepath.Dir(root), which keeps a trailing slash.
	name := filepath.Base(root)
	if rel, err := filepath.Rel(filepath.Dir(root), root); err == nil {
		name = rel
	}
	// WalkDir doesn't follow a link, the root included.
	if dir, err := filepath.EvalSymlinks(root); err == nil {
		root = dir
	}
	var out []FileInfo
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return filepath.SkipAll
			}
			return nil // a file deleted mid-walk is not an error
		}
		if !d.Type().IsRegular() {
			return nil
		}
		st, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out = append(out, FileInfo{Rel: filepath.ToSlash(filepath.Join(name, rel)), Size: st.Size(), ModTime: st.ModTime()})
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out, nil
}

// SessionFile is one transcript on disk.
type SessionFile struct {
	Path    string
	ModTime time.Time
	Size    int64
}

// SessionsUnder lists the transcripts under root whose path relative to
// root's parent isSession accepts, as paths joined to base.
func SessionsUnder(root, base string, isSession func(rel string) bool) ([]SessionFile, error) {
	files, err := WalkFiles(root)
	if err != nil {
		return nil, err
	}
	var out []SessionFile
	for _, f := range files {
		if isSession(f.Rel) {
			out = append(out, SessionFile{Path: filepath.Join(base, filepath.FromSlash(f.Rel)), ModTime: f.ModTime, Size: f.Size})
		}
	}
	return out, nil
}

// WeekFiles is the shared mtime selection every directory-based harness uses.
func WeekFiles(root string, start, end time.Time) ([]string, error) {
	files, err := WalkFiles(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range files {
		if !f.ModTime.Before(start) && f.ModTime.Before(end) {
			out = append(out, f.Rel)
		}
	}
	return out, nil
}

// MaxLine is the longest transcript line a harness reads.
const MaxLine = 32 << 20

// ReadTarZst reads every transcript inside a week's .tar.zst archive into events,
// so analysis can run over archived weeks the same way it runs over disk.
func ReadTarZst(h Harness, path, host string) ([]events.Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	evs, err := ReadTarZstFrom(h, f, host)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return evs, nil
}

// ReadTarZstFrom reads a week's archive from a stream, such as a store
// object, into events. A harness whose transcripts lack a working directory
// (SessionMetadata) gets each session's filled from the metadata file
// archived beside it, when the archive has one.
func ReadTarZstFrom(h Harness, r io.Reader, host string) ([]events.Event, error) {
	return ReadTarZstSkipping(h, r, host, nil)
}

// ReadTarZstSkipping is ReadTarZstFrom that, with skip set, reports a
// session it can't read and goes on to the next; nil fails on the first.
// An unreadable archive stream still fails. A session the archive holds
// at two paths is read once: from the member modified last, and of two
// as new, the one with more events.
func ReadTarZstSkipping(h Harness, r io.Reader, host string, skip func(member string, err error)) ([]events.Event, error) {
	dec, err := zstd.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	tr := tar.NewReader(dec)
	md, _ := h.(SessionMetadata)
	bmd, _ := h.(BatchSessionMetadata)
	cwds := map[string]string{}
	sidechains := map[string]bool{}
	type copied struct {
		mod time.Time
		evs []events.Event
	}
	kept := map[string]copied{}
	var order []string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if md != nil {
			if session, ok := md.MetadataSession(hdr.Name); ok {
				cwd, sidechain := md.ReadSessionMetadata(tr)
				if cwd != "" {
					cwds[session] = cwd
				}
				if sidechain {
					sidechains[session] = true
				}
				continue
			}
		}
		if bmd != nil && bmd.IsBatchMetadata(hdr.Name) {
			for session, cwd := range bmd.ReadBatchMetadata(tr) {
				if cwd != "" && cwds[session] == "" {
					cwds[session] = cwd
				}
			}
			continue
		}
		session, ok := h.SessionID(hdr.Name)
		if !ok {
			continue
		}
		evs, err := h.ReadSession(tr, session, host)
		if err != nil {
			if skip != nil {
				skip(hdr.Name, err)
				continue
			}
			return nil, fmt.Errorf("%s: %w", hdr.Name, err)
		}
		prev, seen := kept[session]
		switch {
		case !seen:
			order = append(order, session)
		case len(prev.evs) == 0 && len(evs) > 0:
			// An empty copy never wins.
		case len(evs) == 0, hdr.ModTime.Before(prev.mod), hdr.ModTime.Equal(prev.mod) && len(evs) <= len(prev.evs):
			continue
		}
		kept[session] = copied{hdr.ModTime, evs}
	}
	var out []events.Event
	for _, session := range order {
		out = append(out, kept[session].evs...)
	}
	// The metadata may come after its transcript in the tar, so fill at the end.
	for i := range out {
		if out[i].CWD == "" {
			out[i].CWD = cwds[out[i].Session]
		}
		if sidechains[out[i].Session] {
			out[i].Sidechain = true
		}
	}
	return out, nil
}
