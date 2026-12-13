// backend/internal/metricsagg/aggregator.go
package metricsagg

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	"sre-platform/backend/internal/histogramquantile"
)

// Aggregator derives per-pod deltas before combining each route for the Sink.
type Aggregator struct {
	source    Source
	sink      Sink
	quantiles []float64

	mu   sync.Mutex
	prev PodSamples
}

// New builds an Aggregator. quantiles is copied so the caller can't mutate
// it after construction.
func New(source Source, sink Sink, quantiles []float64) *Aggregator {
	return &Aggregator{
		source:    source,
		sink:      sink,
		quantiles: append([]float64(nil), quantiles...),
		prev:      make(PodSamples),
	}
}

// Run polls on interval until ctx is cancelled — same blocking-until-
// cancelled shape as k8swatch.Watcher.Run, driven by a time.Ticker instead
// of an informer. Unlike Watcher.Run, a failed poll (see Tick) is logged
// and does not stop the loop or return an error: a live metrics feed
// hiccuping is not worth taking the whole backend down for.
func (a *Aggregator) Run(ctx context.Context, interval time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			a.Tick(ctx)
		}
	}
}

// Tick serializes polls so concurrent callers cannot replace a newer baseline
// with older data. A failed discovery leaves all baselines intact.
func (a *Aggregator) Tick(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()

	curr, err := a.source.Poll(ctx)
	if err != nil {
		slog.Error("metricsagg: Source.Poll failed, skipping this interval", "error", err)
		return
	}

	windows := make(map[SeriesKey]seriesWindow)
	next := make(PodSamples, len(curr))
	for pod, samples := range curr {
		previous := a.prev[pod]
		if samples == nil {
			next[pod] = previous
			continue
		}
		next[pod] = samples
		for key, sample := range samples {
			if len(sample.Buckets) == 0 || !math.IsInf(sample.Buckets[len(sample.Buckets)-1].UpperBound, 1) {
				slog.Warn("metricsagg: skipping histogram without a final +Inf bucket", "pod", pod, "series", key)
				delete(samples, key)
				continue
			}
			baseline, hadBaseline := previous[key]
			if !hadBaseline {
				// Historical cumulative counts establish a baseline but are
				// not observations from this polling window.
				if _, exists := windows[key]; !exists {
					windows[key] = seriesWindow{}
				}
				continue
			}
			elapsed := sample.Time.Sub(baseline.Time)
			if elapsed <= 0 {
				// A shared cache can return the last observation again.
				samples[key] = baseline
				continue
			}
			delta, reset, err := histogramquantile.Delta(baseline.Buckets, sample.Buckets)
			if err != nil {
				slog.Warn("metricsagg: histogram schema changed, establishing a new baseline",
					"pod", pod, "series", key, "error", err)
				continue
			}
			window := windows[key]
			window.add(delta, elapsed, reset)
			windows[key] = window
		}
	}
	a.prev = next

	for key, window := range windows {
		result := histogramquantile.Result{
			RequestsPerSecond: window.rate,
			Reset:             window.reset,
		}
		if !window.incompatible && len(window.buckets) > 0 {
			result.Quantiles = make(map[float64]float64, len(a.quantiles))
			for _, q := range a.quantiles {
				value, err := histogramquantile.Quantile(window.buckets, q)
				if err != nil {
					slog.Warn("metricsagg: invalid quantile", "series", key, "error", err)
					continue
				}
				result.Quantiles[q] = value
			}
		}
		a.sink.Publish(key, result)
	}
}

type seriesWindow struct {
	buckets      []histogramquantile.Bucket
	rate         float64
	reset        bool
	incompatible bool
}

func (w *seriesWindow) add(delta []histogramquantile.Bucket, elapsed time.Duration, reset bool) {
	w.rate += float64(delta[len(delta)-1].CumulativeCount) / elapsed.Seconds()
	w.reset = w.reset || reset
	// Empty deltas do not affect the shape of a nonempty histogram.
	if w.incompatible || delta[len(delta)-1].CumulativeCount == 0 {
		return
	}
	if w.buckets == nil {
		w.buckets = delta
		return
	}
	if len(w.buckets) != len(delta) {
		w.incompatible = true
		return
	}
	for i, bucket := range delta {
		if bucket.UpperBound != w.buckets[i].UpperBound {
			// A mixed exporter configuration can still contribute to RPS.
			// There is no common latency histogram with these buckets.
			w.incompatible = true
			return
		}
		w.buckets[i].CumulativeCount += bucket.CumulativeCount
	}
}
