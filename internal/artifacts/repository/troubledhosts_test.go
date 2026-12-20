package repository

import (
	"testing"
	"time"
)

func TestTroubledHostIsPausedAfterSeveralFilesInARow(t *testing.T) {
	t.Parallel()

	type event struct {
		// after is how long after the event before it this one happens.
		after  time.Duration
		failed string
		// answered is that the host answered, when no file failed.
		answered bool
	}

	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	for _, tt := range []struct {
		name   string
		events []event
		// pausedFor is how long the host is paused after the last event.
		pausedFor time.Duration
	}{
		{
			name: "one file that keeps failing",
			events: []event{
				{
					failed: "a",
				},
				{
					after:  2 * time.Minute,
					failed: "a",
				},
				{
					after:  2 * time.Minute,
					failed: "a",
				},
			},
		},
		{
			name: "three files at once",
			events: []event{
				{
					failed: "a",
				},
				{
					failed: "b",
				},
				{
					failed: "c",
				},
			},
			pausedFor: time.Minute,
		},
		{
			name: "three files that each hang for longer than the pause",
			events: []event{
				{
					failed: "a",
				},
				{
					after:  90 * time.Second,
					failed: "b",
				},
				{
					after:  90 * time.Second,
					failed: "c",
				},
			},
			pausedFor: time.Minute,
		},
		{
			name: "an answer in between",
			events: []event{
				{
					failed: "a",
				},
				{
					failed: "b",
				},
				{
					answered: true,
				},
				{
					failed: "c",
				},
			},
		},
		{
			name: "files that failed long ago",
			events: []event{
				{
					failed: "a",
				},
				{
					failed: "b",
				},
				{
					after:  time.Hour,
					failed: "c",
				},
			},
		},
		{
			name: "a late failure during the pause",
			events: []event{
				{
					failed: "a",
				},
				{
					failed: "b",
				},
				{
					failed: "c",
				},
				{
					after:  40 * time.Second,
					failed: "d",
				},
			},
			pausedFor: 20 * time.Second,
		},
		{
			name: "one failure after a pause",
			events: []event{
				{
					failed: "a",
				},
				{
					failed: "b",
				},
				{
					failed: "c",
				},
				{
					after:  2 * time.Minute,
					failed: "a",
				},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var hosts troubledHosts

			now := start

			for _, e := range tt.events {
				now = now.Add(e.after)

				if e.answered {
					hosts.forget("host")
				} else {
					hosts.remember("host", e.failed, now, time.Minute)
				}
			}

			if tt.pausedFor > 0 && !hosts.paused("host", now.Add(tt.pausedFor-time.Second)) {
				t.Errorf("the host is not paused for %s", tt.pausedFor)
			}

			if hosts.paused("host", now.Add(tt.pausedFor)) {
				t.Errorf("the host is paused for longer than %s", tt.pausedFor)
			}

			if hosts.paused("other", now) {
				t.Error("another host is paused")
			}
		})
	}
}
