package adapters

import (
	"io"

	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/harness"
)

// formatted is a harness recall doesn't know by name whose transcripts are
// in a known harness's format, such as Claude Code run with another config
// directory. It reads through that adapter and names itself, and its
// events, by its own name, so its archives and observations stay apart.
type formatted struct {
	harness.Harness
	name string
}

func (f *formatted) Name() string { return f.name }

func (f *formatted) ReadSessionFile(path, host string) ([]events.Event, error) {
	evs, err := f.Harness.ReadSessionFile(path, host)
	return f.own(evs), err
}

func (f *formatted) ReadSession(r io.Reader, session, host string) ([]events.Event, error) {
	evs, err := f.Harness.ReadSession(r, session, host)
	return f.own(evs), err
}

func (f *formatted) own(evs []events.Event) []events.Event {
	for i := range evs {
		evs[i].Harness = f.name
	}
	return evs
}

// MetadataSession and ReadSessionMetadata pass through to an adapter that
// reads session metadata, so an archive read still recovers the cwd.
func (f *formatted) MetadataSession(path string) (string, bool) {
	if md, ok := f.Harness.(harness.SessionMetadata); ok {
		return md.MetadataSession(path)
	}
	return "", false
}

func (f *formatted) ReadSessionMetadata(r io.Reader) (string, bool) {
	if md, ok := f.Harness.(harness.SessionMetadata); ok {
		return md.ReadSessionMetadata(r)
	}
	return "", false
}

// BatchMetadataMember, IsBatchMetadata, and ReadBatchMetadata pass through to
// an adapter that archives and reads a batch session-metadata index.
func (f *formatted) BatchMetadataMember(weekFiles []string) (string, []byte, bool) {
	if bmd, ok := f.Harness.(harness.BatchSessionMetadata); ok {
		return bmd.BatchMetadataMember(weekFiles)
	}
	return "", nil, false
}

func (f *formatted) IsBatchMetadata(path string) bool {
	if bmd, ok := f.Harness.(harness.BatchSessionMetadata); ok {
		return bmd.IsBatchMetadata(path)
	}
	return false
}

func (f *formatted) ReadBatchMetadata(r io.Reader) map[string]string {
	if bmd, ok := f.Harness.(harness.BatchSessionMetadata); ok {
		return bmd.ReadBatchMetadata(r)
	}
	return nil
}
