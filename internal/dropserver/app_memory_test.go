package dropserver

import (
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func TestEvaluateMemoryRightsizing(t *testing.T) {
	baseHour := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC).Unix()

	t.Run("insufficient_data_without_samples", func(t *testing.T) {
		got := evaluateMemoryRightsizing(memoryRightsizingInput{
			CurrentTier:      1,
			MinTier:          1,
			DeveloperPrivate: true,
			NowUnix:          baseHour + 3600,
		})
		if got.Recommendation.Status != dropapi.MemoryStatusInsufficientData {
			t.Fatalf("got status %q, want insufficient_data", got.Recommendation.Status)
		}
		if got.Recommendation.RecommendedTier != 0 || got.Recommendation.ManifestTierHint != 0 {
			t.Fatalf("unexpected recommendation without data: %+v", got.Recommendation)
		}
	})

	t.Run("upsize_immediately_on_single_oom_kill", func(t *testing.T) {
		got := evaluateMemoryRightsizing(memoryRightsizingInput{
			CurrentTier:      1,
			MinTier:          1,
			DeveloperPrivate: true,
			LatestCurrentMiB: 180,
			LatestLimitMiB:   213,
			LatestMeasuredUnix: baseHour + 120,
			NowUnix:          baseHour + 120,
			Hours: []memoryHourRow{{
				Hour:                baseHour,
				Tier:                1,
				LimitMiB:            213,
				PeakMiB:             210,
				SumCurrentMiB:       180,
				SampleCount:         1,
				ActiveSampleSeconds: 45,
				OOMKills:            1,
			}},
		})
		if got.Recommendation.Status != dropapi.MemoryStatusUpsize {
			t.Fatalf("got status %q, want upsize", got.Recommendation.Status)
		}
		if got.Recommendation.RecommendedTier != 2 {
			t.Fatalf("got recommended tier %d, want 2", got.Recommendation.RecommendedTier)
		}
		if got.Recommendation.ManifestTierHint != 2 {
			t.Fatalf("got manifest tier hint %d, want 2", got.Recommendation.ManifestTierHint)
		}
	})

	t.Run("upsize_on_sustained_pressure_near_ceiling", func(t *testing.T) {
		got := evaluateMemoryRightsizing(memoryRightsizingInput{
			CurrentTier: 1,
			MinTier:     1,
			NowUnix:     baseHour + 7200,
			Hours: []memoryHourRow{
				{Hour: baseHour, Tier: 1, LimitMiB: 213, PeakMiB: 185, SampleCount: 5, ActiveSampleSeconds: 360},
				{Hour: baseHour + 3600, Tier: 1, LimitMiB: 213, PeakMiB: 190, SampleCount: 5, ActiveSampleSeconds: 360},
			},
		})
		if got.Recommendation.Status != dropapi.MemoryStatusUpsize || got.Recommendation.RecommendedTier != 2 {
			t.Fatalf("expected upsize to 2x on sustained 89%% peak, got %+v", got.Recommendation)
		}
	})

	t.Run("downsize_conservatively_with_hysteresis_and_savings", func(t *testing.T) {
		var hours []memoryHourRow
		// 6 distinct UTC hours spanning > 24h, 2.5 active hours total, peak 160 MiB on 4x (limit ~981 MiB = 16%).
		// 1x ceiling is 213 MiB (160/213 = 75% > 60% target headroom) -> must recommend 2x (469 MiB, 34% <= 60%), NOT 1x!
		offsets := []int64{0, 4, 8, 12, 20, 25}
		for _, off := range offsets {
			hours = append(hours, memoryHourRow{
				Hour:                baseHour + off*3600,
				Tier:                4,
				LimitMiB:            981,
				PeakMiB:             160,
				SumCurrentMiB:       130 * 5,
				SampleCount:         5,
				ActiveSampleSeconds: 1500,
			})
		}
		got := evaluateMemoryRightsizing(memoryRightsizingInput{
			CurrentTier:      4,
			MinTier:          1,
			DeveloperPrivate: true,
			LatestCurrentMiB: 120,
			LatestLimitMiB:   981,
			NowUnix:          baseHour + 26*3600,
			Hours:            hours,
		})
		if got.Recommendation.Status != dropapi.MemoryStatusDownsize {
			t.Fatalf("got status %q (%s), want downsize", got.Recommendation.Status, got.Recommendation.Reason)
		}
		if got.Recommendation.RecommendedTier != 2 {
			t.Fatalf("got recommended tier %d, want 2 (1x violates 60%% headroom hysteresis)", got.Recommendation.RecommendedTier)
		}
		if got.Recommendation.SavingsCreditsPerHour != 2 {
			t.Fatalf("got savings %d, want 2", got.Recommendation.SavingsCreditsPerHour)
		}
		if got.Recommendation.ManifestTierHint != 2 {
			t.Fatalf("got manifest hint %d, want 2", got.Recommendation.ManifestTierHint)
		}
	})

	t.Run("downsize_blocked_by_disk_safety_guard", func(t *testing.T) {
		var hours []memoryHourRow
		for _, off := range []int64{0, 4, 8, 12, 20, 25} {
			hours = append(hours, memoryHourRow{
				Hour:                baseHour + off*3600,
				Tier:                4,
				LimitMiB:            981,
				PeakMiB:             80,
				SampleCount:         5,
				ActiveSampleSeconds: 1500,
			})
		}
		// 4.5 GiB disk used: 3x disk is 6 GiB (75% > 70% guard), so must stay at 4x (8 GiB = 56%).
		got := evaluateMemoryRightsizing(memoryRightsizingInput{
			CurrentTier:   4,
			MinTier:       1,
			HasDiskUsed:   true,
			DiskUsedBytes: int64(4.5 * 1024 * 1024 * 1024),
			NowUnix:       baseHour + 26*3600,
			Hours:         hours,
		})
		if got.Recommendation.Status != dropapi.MemoryStatusRightSized || got.Recommendation.RecommendedTier != 4 {
			t.Fatalf("expected disk guard to keep 4x right_sized, got %+v", got.Recommendation)
		}
	})

	t.Run("downsize_respects_catalog_minimum_multiplier", func(t *testing.T) {
		var hours []memoryHourRow
		for _, off := range []int64{0, 4, 8, 12, 20, 25} {
			hours = append(hours, memoryHourRow{
				Hour:                baseHour + off*3600,
				Tier:                4,
				LimitMiB:            981,
				PeakMiB:             50,
				SampleCount:         5,
				ActiveSampleSeconds: 1500,
			})
		}
		got := evaluateMemoryRightsizing(memoryRightsizingInput{
			CurrentTier: 4,
			MinTier:     2,
			NowUnix:     baseHour + 26*3600,
			Hours:       hours,
		})
		if got.Recommendation.Status != dropapi.MemoryStatusDownsize || got.Recommendation.RecommendedTier != 2 {
			t.Fatalf("expected catalog min tier 2, got %+v", got.Recommendation)
		}
	})

	t.Run("right_sized_after_30_min_across_2_hours", func(t *testing.T) {
		got := evaluateMemoryRightsizing(memoryRightsizingInput{
			CurrentTier: 2,
			MinTier:     1,
			NowUnix:     baseHour + 7200,
			Hours: []memoryHourRow{
				{Hour: baseHour, Tier: 2, LimitMiB: 469, PeakMiB: 260, SampleCount: 10, ActiveSampleSeconds: 1000},
				{Hour: baseHour + 3600, Tier: 2, LimitMiB: 469, PeakMiB: 280, SampleCount: 10, ActiveSampleSeconds: 1000},
			},
		})
		if got.Recommendation.Status != dropapi.MemoryStatusRightSized || got.Recommendation.RecommendedTier != 2 {
			t.Fatalf("expected right_sized at 2x, got %+v", got.Recommendation)
		}
	})
}
