package model

import (
	"context"
	"errors"
	"strings"
	"time"
)

// PingPrompt is the prompt Ping sends.
const PingPrompt = "Reply with the single word: ok"

// pingTimeout bounds one Ping.
const pingTimeout = 60 * time.Second

// Ping sends r one short prompt and reports whether an answer came back.
func Ping(ctx context.Context, r Runner, call Call) error {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	out, _, err := r.Run(ctx, call, PingPrompt)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) == "" {
		return errors.New("the answer was blank")
	}
	return nil
}
