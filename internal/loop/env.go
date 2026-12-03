package loop

import (
	"context"
	"io"

	"github.com/micahhausler/recall/internal/clock"
	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/credential"
	"github.com/micahhausler/recall/internal/harness"
	"github.com/micahhausler/recall/internal/model"
	"github.com/micahhausler/recall/internal/review"
	"github.com/micahhausler/recall/internal/store"
)

// Env is one machine's config and the things tests fake.
type Env struct {
	Home      string
	Settings  *config.Settings
	Harnesses []harness.Harness
	Clock     clock.Clock
	// OpenStore opens the configured store; cmd supplies offline and test stores.
	OpenStore   func(context.Context) (store.Store, error)
	NewRunner   func() (model.Runner, error)
	NewEditor   func() (model.Editor, error) // model.ErrNoEditor selects text mode
	Publisher   func(name string) (review.Publisher, error)
	Credentials func() credential.Source
	// Out and Log go to internal/learn types that already take a writer.
	Out, Log io.Writer
	// Report hears every Event as it happens; nil drops them.
	Report func(Event)
	// Locked says the caller holds the state lock.
	Locked          bool
	NoOwnerEvidence bool // tests only
}

// Event is one thing a step did that recall tells the owner about.
type Event interface{ event() }

func (e *Env) emit(ev Event) {
	if e.Report != nil {
		e.Report(ev)
	}
}

// Emit is emit for the steps cmd/recall still holds.
func (e *Env) Emit(ev Event) { e.emit(ev) }
