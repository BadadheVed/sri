// backend/internal/beylascrape/beylascrape.go
package beylascrape

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"

	"sre-platform/backend/internal/histogramquantile"
	"sre-platform/backend/internal/metricsagg"
)

// Config holds what's needed to discover and scrape Beyla pods.
type Config struct {
	// PodSelector is a Kubernetes label selector identifying Beyla's own
	// pods (e.g. "app.kubernetes.io/name=beyla") — depends on how Beyla
	// was deployed, so it's configuration, not a constant.
	PodSelector string
	// Namespace restricts pod discovery to one namespace; empty searches
	// every namespace.
	Namespace string
	// Port is the port Beyla's Prometheus exporter listens on
	// (BEYLA_PROMETHEUS_PORT / prometheus_export.port on Beyla's side).
	Port int
	// Timeout bounds each pod's individual scrape HTTP GET.
	Timeout time.Duration
	// CacheTTL, when > 0, lets Poll (metricsagg) and ScrapeEdgeCounters
	// (topology) share one HTTP fetch per pod: a pod's /metrics text is
	// reused for CacheTTL, and concurrent callers share an in-flight fetch.
	// Set it below the poll interval (e.g. half of it) so each tick still
	// sees fresh data. Zero disables caching.
	CacheTTL time.Duration
}

// Source implements metricsagg.Source by discovering Beyla pods via the
// Kubernetes API and scraping each one's Prometheus /metrics endpoint.
type Source struct {
	clientset  kubernetes.Interface
	httpClient *http.Client
	cfg        Config

	cacheMu sync.Mutex
	cache   map[string]*cacheEntry
}

// NewSource builds a Source. httpClient may be nil, in which case
// http.DefaultClient is used.
func NewSource(clientset kubernetes.Interface, httpClient *http.Client, cfg Config) *Source {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Source{clientset: clientset, httpClient: httpClient, cfg: cfg, cache: map[string]*cacheEntry{}}
}

// Poll keeps cumulative counters separate until each pod's delta and rate
// can be computed. Failed scrapes leave the pod's previous baseline intact.
func (s *Source) Poll(ctx context.Context) (metricsagg.PodSamples, error) {
	pods, err := s.discoverTargets(ctx)
	if err != nil {
		return nil, err
	}

	poll := make(metricsagg.PodSamples, len(pods))
	for _, pod := range pods {
		identity := pod.identity()
		poll[identity] = nil
		text, at, err := s.fetch(ctx, pod)
		if err != nil {
			slog.Warn("beylascrape: scraping pod failed, skipping", "pod_ip", pod.ip, "error", err)
			continue
		}
		series, err := ParseMetrics(text)
		if err != nil {
			slog.Warn("beylascrape: parsing pod metrics failed, skipping", "pod_ip", pod.ip, "error", err)
			continue
		}
		samples := make(map[metricsagg.SeriesKey]histogramquantile.Sample, len(series))
		for key, buckets := range series {
			samples[key] = histogramquantile.Sample{Buckets: buckets, Time: at}
		}
		poll[identity] = samples
	}
	return poll, nil
}
