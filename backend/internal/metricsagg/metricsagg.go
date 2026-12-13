// backend/internal/metricsagg/metricsagg.go
package metricsagg

import (
	"context"

	"sre-platform/backend/internal/histogramquantile"
)

// SeriesKey identifies one Beyla-exposed HTTP route's histogram series.
type SeriesKey struct {
	Namespace string
	Service   string
	Route     string
	Method    string
}

// PodSamples holds the cumulative series for each discovered pod. A nil
// series map means the scrape failed, while an empty map means the pod no
// longer exposes any series. An absent pod has been removed from discovery.
type PodSamples map[string]map[SeriesKey]histogramquantile.Sample

// Source produces one poll's worth of per-pod cumulative histogram samples.
// The caller owns the returned maps and treats the bucket slices as read-only.
type Source interface {
	Poll(ctx context.Context) (PodSamples, error)
}

// Sink receives one series' newly aggregated Result. httpserver.MetricsHub
// implements this in production.
type Sink interface {
	Publish(key SeriesKey, result histogramquantile.Result)
}
