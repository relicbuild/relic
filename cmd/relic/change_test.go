package main

import (
	"slices"
	"testing"

	relicv1 "relic/api/gen/relic/v1"
)

func TestChangedFields(t *testing.T) {
	t.Parallel()

	before := func() *relicv1.Repository {
		return &relicv1.Repository{
			Name:        "mirror",
			Description: "first",
			Environments: []string{
				"PROD",
			},
			Remote: &relicv1.RemoteRepositorySettings{
				Url:          "https://registry.example.com",
				CooldownDays: 3,
			},
		}
	}

	tests := []struct {
		name   string
		change func(*relicv1.Repository)
		want   []string
	}{
		{
			name:   "nothing",
			change: func(*relicv1.Repository) {},
		},
		{
			name: "a cleared field, a list and a nested field",
			change: func(r *relicv1.Repository) {
				r.Description, r.Environments, r.Remote.CooldownDays = "", []string{
					"DEV",
				}, 7
			},
			want: []string{
				"description",
				"environments",
				"remote.cooldown_days",
			},
		},
		{
			name: "an optional field set to zero",
			change: func(r *relicv1.Repository) {
				r.Remote.MissedRetrievalCachePeriodSeconds = new(int64(0))
			},
			want: []string{
				"remote.missed_retrieval_cache_period_seconds",
			},
		},
		{
			name: "a nested message that goes and one that comes",
			change: func(r *relicv1.Repository) {
				r.Remote, r.Virtual = nil, &relicv1.VirtualRepositorySettings{
					DeployTo: "x",
				}
			},
			want: []string{
				"remote",
				"virtual",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			after := before()
			tt.change(after)

			got := changedFields(before().ProtoReflect(), after.ProtoReflect(), "")
			slices.Sort(got)

			if !slices.Equal(got, tt.want) {
				t.Errorf("changed fields = %v, want %v", got, tt.want)
			}
		})
	}
}
