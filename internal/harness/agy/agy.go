// Package agy reads Google Antigravity CLI's transcripts and skill inventory.
package agy

import (
	"bufio"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness"
)

// New opens Antigravity's chat history under ~/.gemini/antigravity-cli/brain.
func New(s config.HarnessSettings) (harness.Harness, error) {
	return &adapter{source: s.Source}, nil
}

type adapter struct {
	source string
}

func (a *adapter) Name() string      { return config.HarnessAgy }
func (a *adapter) SourceDir() string { return a.source }

// root is the Antigravity CLI state directory (~/.gemini/antigravity-cli by default).
func (a *adapter) root() string { return filepath.Dir(a.source) }

// geminiRoot is the parent config directory (~/.gemini by default).
func (a *adapter) geminiRoot() string { return filepath.Dir(a.root()) }

func validSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`)
}

func directSessionID(rel string) (string, bool) {
	parts := strings.Split(rel, "/")
	if len(parts) != 4 || !validSegment(parts[0]) {
		return "", false
	}
	if parts[1] != ".system_generated" || parts[2] != "logs" {
		return "", false
	}
	if parts[3] != "transcript_full.jsonl" && parts[3] != "transcript.jsonl" {
		return "", false
	}
	return parts[0], true
}

func directMetadataSession(rel string) (string, bool) {
	parts := strings.Split(rel, "/")
	if len(parts) != 4 || !validSegment(parts[0]) {
		return "", false
	}
	if parts[1] != ".system_generated" || parts[2] != "subagents" {
		return "", false
	}
	if !strings.HasSuffix(parts[3], ".json") {
		return "", false
	}
	child := strings.TrimSuffix(parts[3], ".json")
	if !validSegment(child) {
		return "", false
	}
	return child, true
}

func (a *adapter) sourcePrefix() string {
	if rel, err := filepath.Rel(filepath.Dir(a.source), a.source); err == nil {
		return filepath.ToSlash(rel)
	}
	return filepath.Base(a.source)
}

func (a *adapter) relUnderSource(rel string) (string, bool) {
	rel = filepath.ToSlash(rel)
	prefix := a.sourcePrefix()
	if prefix == "." {
		return rel, true
	}
	return strings.CutPrefix(rel, prefix+"/")
}

// SessionID returns <id> for <source>/<id>/.system_generated/logs/transcript_full.jsonl
// or transcript.jsonl, or an archive member <prefix>/<id>/.system_generated/logs/....
func (a *adapter) SessionID(p string) (string, bool) {
	if a.source != "" && filepath.IsAbs(p) {
		if rel, err := filepath.Rel(a.source, p); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return directSessionID(filepath.ToSlash(rel))
		}
	}
	slash := path.Clean(filepath.ToSlash(p))
	if !path.IsAbs(slash) {
		if id, ok := directSessionID(slash); ok {
			return id, true
		}
		if top, rest, ok := strings.Cut(slash, "/"); ok && validSegment(top) {
			return directSessionID(rest)
		}
		return "", false
	}
	base := path.Base(slash)
	if base != "transcript_full.jsonl" && base != "transcript.jsonl" {
		return "", false
	}
	logsDir := path.Dir(slash)
	if path.Base(logsDir) != "logs" {
		return "", false
	}
	sysDir := path.Dir(logsDir)
	if path.Base(sysDir) != ".system_generated" {
		return "", false
	}
	id := path.Base(path.Dir(sysDir))
	if !validSegment(id) {
		return "", false
	}
	return id, true
}

// Sessions lists one transcript per session directly under SourceDir, preferring
// transcript_full.jsonl over transcript.jsonl.
func (a *adapter) Sessions() ([]harness.SessionFile, error) {
	files, err := harness.WalkFiles(a.source)
	if err != nil {
		return nil, err
	}
	byID := map[string]harness.FileInfo{}
	for _, f := range files {
		rel, ok := a.relUnderSource(f.Rel)
		if !ok {
			continue
		}
		id, ok := directSessionID(rel)
		if !ok {
			continue
		}
		prev, seen := byID[id]
		if !seen || (path.Base(f.Rel) == "transcript_full.jsonl" && path.Base(prev.Rel) != "transcript_full.jsonl") {
			byID[id] = f
		}
	}
	base := a.root()
	out := make([]harness.SessionFile, 0, len(byID))
	for _, f := range byID {
		out = append(out, harness.SessionFile{
			Path:    filepath.Join(base, filepath.FromSlash(f.Rel)),
			ModTime: f.ModTime,
			Size:    f.Size,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// WeekFiles selects each session's preferred transcript (transcript_full.jsonl,
// falling back to transcript.jsonl) modified in [start, end), plus subagent
// descriptors modified in [start, end) or matching any selected child session.
func (a *adapter) WeekFiles(start, end time.Time) ([]string, error) {
	files, err := harness.WalkFiles(a.source)
	if err != nil {
		return nil, err
	}
	byID := map[string]harness.FileInfo{}
	type descFile struct {
		child string
		info  harness.FileInfo
	}
	var descs []descFile
	for _, f := range files {
		rel, ok := a.relUnderSource(f.Rel)
		if !ok {
			continue
		}
		if id, ok := directSessionID(rel); ok {
			prev, seen := byID[id]
			if !seen || (path.Base(f.Rel) == "transcript_full.jsonl" && path.Base(prev.Rel) != "transcript_full.jsonl") {
				byID[id] = f
			}
			continue
		}
		if child, ok := directMetadataSession(rel); ok {
			descs = append(descs, descFile{child: child, info: f})
		}
	}
	selected := map[string]bool{}
	var out []string
	for id, f := range byID {
		if !f.ModTime.Before(start) && f.ModTime.Before(end) {
			out = append(out, f.Rel)
			selected[id] = true
		}
	}
	for _, d := range descs {
		if selected[d.child] || (!d.info.ModTime.Before(start) && d.info.ModTime.Before(end)) {
			out = append(out, d.info.Rel)
		}
	}
	sort.Strings(out)
	return out, nil
}

// MetadataSession returns <child> for <source>/<parent>/.system_generated/subagents/<child>.json
// or an archive member <prefix>/<parent>/.system_generated/subagents/<child>.json.
func (a *adapter) MetadataSession(p string) (string, bool) {
	if a.source != "" && filepath.IsAbs(p) {
		if rel, err := filepath.Rel(a.source, p); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return directMetadataSession(filepath.ToSlash(rel))
		}
	}
	slash := path.Clean(filepath.ToSlash(p))
	if !path.IsAbs(slash) {
		if child, ok := directMetadataSession(slash); ok {
			return child, true
		}
		if top, rest, ok := strings.Cut(slash, "/"); ok && validSegment(top) {
			return directMetadataSession(rest)
		}
		return "", false
	}
	base := path.Base(slash)
	if !strings.HasSuffix(base, ".json") {
		return "", false
	}
	child := strings.TrimSuffix(base, ".json")
	if !validSegment(child) {
		return "", false
	}
	subDir := path.Dir(slash)
	if path.Base(subDir) != "subagents" {
		return "", false
	}
	sysDir := path.Dir(subDir)
	if path.Base(sysDir) != ".system_generated" {
		return "", false
	}
	parent := path.Base(path.Dir(sysDir))
	if !validSegment(parent) {
		return "", false
	}
	return child, true
}

// ReadSessionMetadata parses a subagent descriptor JSON into its working
// directory and marks the session as a sidechain.
func (a *adapter) ReadSessionMetadata(r io.Reader) (string, bool) {
	var meta struct {
		WorkspaceURIs []string `json:"workspaceUris"`
	}
	if json.NewDecoder(r).Decode(&meta) != nil {
		return "", true
	}
	for _, u := range meta.WorkspaceURIs {
		if p := uriToPath(u); p != "" {
			return p, true
		}
	}
	return "", true
}

const batchMetadataPath = "cache/conversation_metadata.json"

type batchMetaFile struct {
	Conversations map[string]batchMetaEntry `json:"conversations"`
}

type batchMetaEntry struct {
	Summary batchMetaSummary `json:"summary"`
}

type batchMetaSummary struct {
	WorkspaceURIs []string `json:"WorkspaceURIs"`
}

// BatchMetadataMember builds a filtered cache/conversation_metadata.json member
// containing only the workspace URIs for sessions in weekFiles.
func (a *adapter) BatchMetadataMember(weekFiles []string) (string, []byte, bool) {
	covered := map[string]bool{}
	var ids []string
	seen := map[string]bool{}
	for _, f := range weekFiles {
		if child, ok := a.MetadataSession(f); ok {
			if fp, err := os.Open(filepath.Join(a.root(), filepath.FromSlash(f))); err == nil {
				cwd, _ := a.ReadSessionMetadata(fp)
				fp.Close()
				if cwd != "" {
					covered[child] = true
				}
			}
			continue
		}
		if id, ok := a.SessionID(f); ok && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return "", nil, false
	}
	cwds := a.readLocalBatchCWDs()
	var missing []string
	for _, id := range ids {
		if !covered[id] && cwds[id] == "" {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		a.fillFromHistory(cwds, missing)
		a.fillFromLastConversations(cwds, missing)
	}
	out := batchMetaFile{Conversations: map[string]batchMetaEntry{}}
	for _, id := range ids {
		if covered[id] {
			continue
		}
		if cwd := cwds[id]; cwd != "" {
			out.Conversations[id] = batchMetaEntry{
				Summary: batchMetaSummary{WorkspaceURIs: []string{pathToURI(cwd)}},
			}
		}
	}
	if len(out.Conversations) == 0 {
		return "", nil, false
	}
	data, err := json.Marshal(out)
	if err != nil {
		return "", nil, false
	}
	return batchMetadataPath, data, true
}

// IsBatchMetadata reports whether path is cache/conversation_metadata.json.
func (a *adapter) IsBatchMetadata(p string) bool {
	return filepath.ToSlash(p) == batchMetadataPath
}

// ReadBatchMetadata parses cache/conversation_metadata.json into session id -> cwd.
func (a *adapter) ReadBatchMetadata(r io.Reader) map[string]string {
	var meta batchMetaFile
	if json.NewDecoder(r).Decode(&meta) != nil || len(meta.Conversations) == 0 {
		return nil
	}
	out := make(map[string]string, len(meta.Conversations))
	for id, entry := range meta.Conversations {
		for _, u := range entry.Summary.WorkspaceURIs {
			if p := uriToPath(u); p != "" {
				out[id] = p
				break
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ReadSessionFile reads one transcript from disk and populates CWD and Sidechain
// from local Antigravity metadata files.
func (a *adapter) ReadSessionFile(p, host string) ([]events.Event, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	session, _ := a.SessionID(p)
	evs, err := a.ReadSession(f, session, host)
	if err != nil {
		return nil, err
	}
	cwd, sidechain := a.localMeta(session)
	if cwd != "" || sidechain {
		for i := range evs {
			if evs[i].CWD == "" && cwd != "" {
				evs[i].CWD = cwd
			}
			if sidechain {
				evs[i].Sidechain = true
			}
		}
	}
	return evs, nil
}

// localMeta resolves a session's working directory and sidechain flag from local files.
func (a *adapter) localMeta(session string) (cwd string, sidechain bool) {
	if session == "" {
		return "", false
	}
	if matches, _ := filepath.Glob(filepath.Join(a.source, "*", ".system_generated", "subagents", session+".json")); len(matches) > 0 {
		sidechain = true
		for _, m := range matches {
			if f, err := os.Open(m); err == nil {
				cwd, _ = a.ReadSessionMetadata(f)
				f.Close()
				if cwd != "" {
					break
				}
			}
		}
	}
	if cwd != "" {
		return cwd, sidechain
	}
	if cwds := a.readLocalBatchCWDs(); cwds[session] != "" {
		return cwds[session], sidechain
	}
	m := map[string]string{}
	a.fillFromHistory(m, []string{session})
	if m[session] != "" {
		return m[session], sidechain
	}
	a.fillFromLastConversations(m, []string{session})
	return m[session], sidechain
}

func (a *adapter) readLocalBatchCWDs() map[string]string {
	f, err := os.Open(filepath.Join(a.root(), "cache", "conversation_metadata.json"))
	if err != nil {
		return map[string]string{}
	}
	defer f.Close()
	if m := a.ReadBatchMetadata(f); m != nil {
		return m
	}
	return map[string]string{}
}

func (a *adapter) fillFromHistory(dst map[string]string, ids []string) {
	need := map[string]bool{}
	for _, id := range ids {
		if dst[id] == "" {
			need[id] = true
		}
	}
	if len(need) == 0 {
		return
	}
	f, err := os.Open(filepath.Join(a.root(), "history.jsonl"))
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), harness.MaxLine)
	for sc.Scan() {
		var rec struct {
			ConversationID string `json:"conversationId"`
			Workspace      string `json:"workspace"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		if need[rec.ConversationID] && rec.Workspace != "" {
			dst[rec.ConversationID] = rec.Workspace
			delete(need, rec.ConversationID)
			if len(need) == 0 {
				return
			}
		}
	}
}

func (a *adapter) fillFromLastConversations(dst map[string]string, ids []string) {
	need := map[string]bool{}
	for _, id := range ids {
		if dst[id] == "" {
			need[id] = true
		}
	}
	if len(need) == 0 {
		return
	}
	data, err := os.ReadFile(filepath.Join(a.root(), "cache", "last_conversations.json"))
	if err != nil {
		return
	}
	var last map[string]string
	if json.Unmarshal(data, &last) != nil {
		return
	}
	for dir, cid := range last {
		if need[cid] && dir != "" {
			dst[cid] = dir
		}
	}
}

func uriToPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.HasPrefix(raw, "file://") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Path == "" {
		return strings.TrimPrefix(raw, "file://")
	}
	return u.Path
}

func pathToURI(p string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(p)}).String()
}

// ContextFiles lists Antigravity's global rule files that exist on disk.
func (a *adapter) ContextFiles() []string {
	g := a.geminiRoot()
	candidates := []string{
		filepath.Join(g, "GEMINI.md"),
		filepath.Join(g, "AGENTS.md"),
		filepath.Join(g, "config", "GEMINI.md"),
		filepath.Join(g, "config", "AGENTS.md"),
	}
	var out []string
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			out = append(out, p)
		}
	}
	rulesDir := filepath.Join(g, "config", "rules")
	entries, err := os.ReadDir(rulesDir)
	if err == nil {
		var rules []string
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			p := filepath.Join(rulesDir, e.Name())
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				rules = append(rules, p)
			}
		}
		sort.Strings(rules)
		out = append(out, rules...)
	}
	return out
}

// Memories returns none: Antigravity's built-in memory layout isn't modeled.
func (a *adapter) Memories() ([]harness.Memory, error) { return nil, nil }
