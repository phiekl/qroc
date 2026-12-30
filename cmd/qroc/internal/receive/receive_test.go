// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package receive

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"pxy.se/go/croc-client/src/croc"

	"pxy.se/go/qroc"
	"pxy.se/go/qroc/cmd/qroc/internal/pretty"
)

func TestExplain(t *testing.T) {
	reset := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	for _, tt := range []struct {
		name  string
		err   error
		title string
	}{
		{"reset during key exchange", fmt.Errorf("%w, or the other side has left: %w", croc.ErrCode, reset), "Connection lost"},
		{"peer left", errors.Join(croc.ErrCode, errors.New("peer left")), "Connection lost"},
		{"no sender", fmt.Errorf("%w: another receiver", croc.ErrNoSender), "Connection lost"},
		{"file room", fmt.Errorf("%w: unexpected message", qroc.ErrConnectionLost), "Connection lost"},
		{"timeout", fmt.Errorf("%w: %w", croc.ErrCode, os.ErrDeadlineExceeded), "Connection timed out"},
		{"code", croc.ErrCode, "Transfer codes do not match"},
		{"relay", croc.ErrRelay, "Could not join the relay"},
		{"password", errors.Join(croc.ErrRelay, croc.ErrPassword), "Relay password rejected"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := fmt.Errorf("receive: %w", tt.err)
			f, ok := errors.AsType[*Failure](explain(tt.err))
			if !ok || f.Title != tt.title || f.Hint == "" || f.Detail != pretty.Error(err) {
				t.Fatalf("unexpected explanation: %+v", f)
			}
		})
	}
	// croc puts the error of each relay address on its own line.
	both := errors.Join(errors.New("IPv4 failed"), errors.New("IPv6 failed"))
	const want = "receive: could not connect to the relay: IPv4 failed. IPv6 failed"
	if got := explain(fmt.Errorf("%w: %w", croc.ErrRelay, both)).Error(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if err := explain(croc.ErrNotText); !errors.Is(err, croc.ErrNotText) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestWaitForText(t *testing.T) {
	type attempt struct {
		joined bool
		// delay is how long joining takes, and lasts how long it then waits.
		delay, lasts time.Duration
		err          error
	}
	const hours = 3 * time.Hour
	noSender := fmt.Errorf("%w: %w", croc.ErrNoSender, croc.ErrCode)
	closed := attempt{joined: true, lasts: hours, err: noSender}
	early := attempt{joined: true, lasts: time.Minute, err: noSender}
	atOnce := attempt{joined: true, err: noSender}
	slow := attempt{joined: true, delay: 4 * time.Second, err: noSender}
	unreachable := attempt{err: croc.ErrRelay}
	received := attempt{joined: true, lasts: time.Minute}
	for _, tt := range []struct {
		name string
		// The last attempt is the result of all further ones.
		attempts []attempt
		// tries is how often it should join, and lasts how long that takes.
		tries int
		lasts time.Duration
		err   error
	}{
		{"text", []attempt{received}, 1, time.Minute, nil},
		{"closed rooms", []attempt{closed, closed, received}, 3, 2*hours + time.Minute + 2*rejoinPause, nil},
		{"relay is back", []attempt{closed, unreachable, unreachable, received}, 4, hours + time.Minute + 3*rejoinPause, nil},
		{"relay is gone", []attempt{closed, unreachable}, 41, hours + RejoinLimit, croc.ErrRelay},
		{"rooms close early", append(slices.Repeat([]attempt{early}, 30), received), 31, 30*(time.Minute+rejoinPause) + time.Minute, nil},
		{"relay closes the room at once", []attempt{atOnce}, 41, RejoinLimit, croc.ErrNoSender},
		{"slow relay closes the room at once", []attempt{slow}, 18, slow.delay + 17*(slow.delay+rejoinPause), croc.ErrNoSender},
		{"first join fails", []attempt{unreachable}, 1, 0, croc.ErrRelay},
		{"other password", []attempt{closed, {err: errors.Join(croc.ErrRelay, croc.ErrPassword)}}, 2, hours + rejoinPause, croc.ErrPassword},
		{"data port fails", []attempt{closed, {joined: true, err: croc.ErrRelay}}, 2, hours + rejoinPause, croc.ErrRelay},
		{"wrong code", []attempt{{joined: true, err: croc.ErrCode}}, 1, 0, croc.ErrCode},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start, tries, reports := time.Now(), 0, 0
				o := croc.Options{Code: "code", Joined: func() { reports++ }}
				text, err := waitForText(t.Context(), o, func(_ context.Context, o croc.Options) (string, error) {
					a := tt.attempts[min(tries, len(tt.attempts)-1)]
					tries++
					if tries > 100 {
						return "", errors.New("it doesn't give up")
					}
					time.Sleep(a.delay)
					if a.joined {
						o.Joined()
					}
					time.Sleep(a.lasts)
					if a.err != nil {
						return "", a.err
					}
					return o.Code, nil
				})
				if !errors.Is(err, tt.err) || (err == nil) != (text == "code") {
					t.Errorf("got %q, %v, want %v", text, err, tt.err)
				}
				if lasts := time.Since(start); tries != tt.tries || lasts != tt.lasts {
					t.Errorf("%d tries in %s, want %d in %s", tries, lasts, tt.tries, tt.lasts)
				}
				if want := tt.attempts[0].joined; (reports == 1) != want || reports > 1 {
					t.Errorf("reported %d times that it has joined", reports)
				}
			})
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), rejoinPause/2)
			defer cancel()
			_, err := waitForText(ctx, croc.Options{}, func(context.Context, croc.Options) (string, error) {
				return "", noSender
			})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("unexpected error: %v", err)
			}
		})
	})
}
