// backend/cmd/backend/main.go
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"sre-platform/backend/internal/beylascrape"
	"sre-platform/backend/internal/chat"
	"sre-platform/backend/internal/clusterhealth"
	"sre-platform/backend/internal/httpserver"
	"sre-platform/backend/internal/incidentqueue"
	"sre-platform/backend/internal/k8swatch"
	"sre-platform/backend/internal/mcpexecute"
	"sre-platform/backend/internal/metricsagg"
	"sre-platform/backend/internal/reconcile"
	"sre-platform/backend/internal/settings"
	"sre-platform/backend/internal/signal"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
	"sre-platform/backend/internal/topology"
	"sre-platform/backend/internal/wiring"
)

// metricsQuantiles is the fixed set of latency percentiles the metrics
// WebSocket feed reports on every publish. Not a Settings field: nothing
// today needs it configurable; promote it if a real caller does.
var metricsQuantiles = []float64{0.5, 0.95, 0.99}

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))

	cfg := settings.Load()
	ctx := context.Background()

	clientset := buildClientset(cfg.Kubeconfig)
	pgStore, err := store.NewPostgresStore(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("connecting to Postgres", "error", err)
		os.Exit(1)
	}
	// Credentials entered in the UI are encrypted with this key; without it
	// that feature is off (wiring.CredentialBox logs the warning).
	box, err := wiring.CredentialBox(cfg)
	if err != nil {
		slog.Error("invalid SETTINGS_ENCRYPTION_KEY", "error", err)
		os.Exit(1)
	}
	publisher, err := incidentqueue.NewClient(ctx, cfg.NATSURL, cfg.NATSToken)
	if err != nil {
		slog.Error("connecting to NATS", "error", err)
		os.Exit(1)
	}
	// The product services (settings, runtime policy, sessions, tickets, chat).
	// The stored policy is loaded here, before anything can act on a signal. A
	// store failure while loading it is fatal (the process exits); only stored
	// values that exist but are corrupt or invalid fail closed (manual mode,
	// no remediation action enabled). The cluster chat asks ai/ over the same
	// NATS connection as the incident queue (request-reply, not JetStream); it
	// reads the cluster and can change nothing.
	product, err := wiring.NewProduct(ctx, cfg, pgStore, box, chat.NewNATS(publisher.Conn(), chat.Timeout))
	if err != nil {
		slog.Error("starting the product API", "error", err)
		os.Exit(1)
	}
	if product.GeneratedSetupToken != "" {
		// Logged once, at boot, and only while no admin exists. Never logged
		// again, and not needed once the first admin has signed up.
		slog.Warn("first-run setup token: use it to create the first admin (Sign up, then paste this token)", "setup_token", product.GeneratedSetupToken)
	}
	warnAboutAPIConfig(cfg)

	slackClient := slackapproval.NewClient(cfg.SlackBotToken, cfg.SlackApprovalChannel, cfg.SlackSigningSecret, http.DefaultClient)
	// Stored Slack credentials override the environment at boot and on change.
	product.WireSlack(ctx, slackClient)
	restarter, err := mcpexecute.NewClient(ctx, cfg.MCPExecuteURL, cfg.MCPExecuteToken)
	if err != nil {
		slog.Error("connecting to mcp-execute-server", "error", err)
		os.Exit(1)
	}
	reconciler := reconcile.New(pgStore, restarter, publisher, slackClient, clientset, cfg.Mode, cfg.CorrelationWindow, cfg.VerifyTimeout)
	// Mode, per-group cap and enabled actions now follow the stored settings.
	reconciler.SetPolicySource(product.Holder)
	// How long a posted approval stays decidable, and the sweep that marks
	// overdue ones expired. Approvals live in the database, so they outlast a
	// restart; the TTL is what bounds them.
	reconciler.SetApprovalTTL(cfg.ApprovalTTL)
	go reconciler.RunApprovalJanitor(ctx)
	watcher := k8swatch.NewWatcher(clientset, func(s signal.Signal) { reconciler.OnSignal(ctx, s) }, cfg.SelfNamespace)

	// metricsHub fans out live latency/throughput to WebSocket clients; the
	// Aggregator publishes into it. Source is beylascrape.NewSource when a
	// Beyla deployment has been configured (cfg.BeylaEnabled) — off by
	// default, since Beyla is a real out-of-band infra prerequisite this
	// backend doesn't deploy itself — otherwise NoopSource, so every poll
	// reports zero series but the hub/route/ws pipeline still runs
	// end-to-end.
	var metricsSource metricsagg.Source = metricsagg.NoopSource{}
	// edgeScraper feeds the topology stream: Beyla's client-side HTTP counters
	// when Beyla is enabled, otherwise NoopScraper so node-only snapshots
	// (Services from the informer cache) still stream.
	var edgeScraper topology.CounterScraper = topology.NoopScraper{}
	if cfg.BeylaEnabled {
		beylaSource := beylascrape.NewSource(clientset, http.DefaultClient, beylascrape.Config{
			PodSelector: cfg.BeylaPodSelector,
			Namespace:   cfg.BeylaNamespace,
			Port:        cfg.BeylaPort,
			Timeout:     10 * time.Second,
			// One shared fetch per Beyla pod per tick: the metrics aggregator
			// and the topology poller both start their tickers at startup
			// with the same interval, so their ticks land together and the
			// second consumer reads the first one's cached /metrics text.
			// Half an interval keeps each tick's data fresh.
			CacheTTL: cfg.MetricsPollInterval / 2,
		})
		metricsSource = beylaSource
		edgeScraper = beylaSource
	}
	metricsHub := httpserver.NewMetricsHub()
	aggregator := metricsagg.New(metricsSource, metricsHub, metricsQuantiles)
	go func() {
		if err := aggregator.Run(ctx, cfg.MetricsPollInterval); err != nil {
			slog.Error("metricsagg.Aggregator.Run exited", "error", err)
		}
	}()

	// Topology: Service/Namespace/Pod informers back the node list (and map
	// Beyla's workload names to Services); the poller turns per-pod edge
	// counters into rates each tick and the hub pushes per-client snapshots
	// over /ws/topology. Nodes stream even without Beyla. Informer sync runs
	// in the background so a slow or unauthorized API server can't block
	// startup (Start logs an error if it takes over 30s); new connections
	// wait up to 10s for it. Wired when TOPOLOGY_WS_TOKEN is set or the
	// product API issues tickets (always, today); otherwise the endpoint is
	// disabled and nothing here runs.
	var topologyHub *topology.Hub
	if cfg.TopologyWSToken == "" && product.Tickets == nil {
		slog.Warn("topology websocket disabled: TOPOLOGY_WS_TOKEN is not set (/ws/topology returns 404)")
	} else {
		nodeProvider := topology.NewK8sNodeProvider(clientset, 10*time.Minute)
		go func() {
			if err := nodeProvider.Start(ctx); err != nil {
				slog.Error("topology node provider failed to start", "error", err)
			}
		}()
		topologyHub = topology.NewHub(nodeProvider)
		go topology.RunTopologyPoller(ctx, cfg.MetricsPollInterval, edgeScraper, topology.NewRateCalculator(cfg.MetricsPollInterval), topologyHub)
	}

	// Every Slack Approve/Deny click is settled by the reconciler against the
	// approval it stored when it posted the request.
	routerOpts := append(product.RouterOptions(cfg), httpserver.WithApprovalDecider(reconciler))
	router := httpserver.NewRouter(slackClient, pgStore, reconciler, cfg.DiagnosisCallbackToken, metricsHub, cfg.MCPReadonlyToken, topologyHub, cfg.TopologyWSToken, routerOpts...)
	go func() {
		slog.Info("listening", "addr", cfg.HTTPAddr)
		if err := http.ListenAndServe(cfg.HTTPAddr, router); err != nil {
			slog.Error("http server exited", "error", err)
			os.Exit(1)
		}
	}()

	// Keeps the in-cluster row of the clusters table (status, version, node
	// count) fresh and marks silent agent clusters disconnected.
	go clusterhealth.RunInCluster(ctx, pgStore, clientset, cfg.ClusterName, clusterhealth.DefaultInterval)

	if err := watcher.Run(ctx); err != nil {
		slog.Error("watcher.Run", "error", err)
		os.Exit(1)
	}
}

// warnAboutAPIConfig logs the settings an operator most often gets wrong or
// should know are on.
func warnAboutAPIConfig(cfg settings.Settings) {
	if len(cfg.AllowedOrigins) == 0 {
		slog.Warn("ALLOWED_ORIGINS is empty: browsers going through the web app will be rejected by the origin check (set it to the web app's origin, e.g. https://sage.example.com)")
	}
	if cfg.AuthAllowSignup {
		slog.Warn("AUTH_ALLOW_SIGNUP=true: anyone who can reach the sign-up page can create a viewer account")
	}
}

func buildClientset(kubeconfig string) kubernetes.Interface {
	restConfig, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		slog.Error("building kubeconfig", "error", err)
		os.Exit(1)
	}
	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		slog.Error("building clientset", "error", err)
		os.Exit(1)
	}
	return clientset
}
