package statistics

import (
	"github.com/markusressel/fan2go/internal/live"
	"github.com/prometheus/client_golang/prometheus"
)

const subsystemStream = "stream"

// StreamCollector exports the counters of the push API (GET /stream/). They count since the process started, not
// since the last config reload.
type StreamCollector struct {
	clients       *prometheus.Desc
	events        *prometheus.Desc
	valuesDropped *prometheus.Desc
	disconnects   *prometheus.Desc
	encodeErrors  *prometheus.Desc
	rejected      *prometheus.Desc
}

func NewStreamCollector() *StreamCollector {
	return &StreamCollector{
		clients: prometheus.NewDesc(prometheus.BuildFQName(namespace, subsystemStream, "clients"),
			"Number of clients connected to the event stream of the REST API",
			nil, nil,
		),
		events: prometheus.NewDesc(prometheus.BuildFQName(namespace, subsystemStream, "events_total"),
			"Number of events sent to the clients of the event stream, by type",
			[]string{"type"}, nil,
		),
		valuesDropped: prometheus.NewDesc(prometheus.BuildFQName(namespace, subsystemStream, "values_dropped_total"),
			"Number of values events a client of the event stream never got, because a newer one replaced them before the client was ready for it (slow clients)",
			nil, nil,
		),
		disconnects: prometheus.NewDesc(prometheus.BuildFQName(namespace, subsystemStream, "disconnects_total"),
			"Number of event streams that ended, by reason: client (the client left), writeTimeout (the client stopped reading) or closed (config reload or shutdown)",
			[]string{"reason"}, nil,
		),
		encodeErrors: prometheus.NewDesc(prometheus.BuildFQName(namespace, subsystemStream, "encode_errors_total"),
			"Number of times data of the event stream couldn't be encoded as JSON (logged at most every 5 minutes)",
			nil, nil,
		),
		rejected: prometheus.NewDesc(prometheus.BuildFQName(namespace, subsystemStream, "rejected_total"),
			"Number of event streams refused with 503, because api.maxStreamClients clients were connected already",
			nil, nil,
		),
	}
}

func (collector *StreamCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- collector.clients
	ch <- collector.events
	ch <- collector.valuesDropped
	ch <- collector.disconnects
	ch <- collector.encodeErrors
	ch <- collector.rejected
}

func (collector *StreamCollector) Collect(ch chan<- prometheus.Metric) {
	stats := live.CurrentStats()
	ch <- prometheus.MustNewConstMetric(collector.clients, prometheus.GaugeValue, float64(stats.Clients))
	for i, eventType := range live.EventTypes {
		ch <- prometheus.MustNewConstMetric(collector.events, prometheus.CounterValue, float64(stats.Events[i]), eventType)
	}
	ch <- prometheus.MustNewConstMetric(collector.valuesDropped, prometheus.CounterValue, float64(stats.ValuesDropped))
	for i, reason := range live.DisconnectReasons {
		ch <- prometheus.MustNewConstMetric(collector.disconnects, prometheus.CounterValue, float64(stats.Disconnects[i]), string(reason))
	}
	ch <- prometheus.MustNewConstMetric(collector.encodeErrors, prometheus.CounterValue, float64(stats.EncodeErrors))
	ch <- prometheus.MustNewConstMetric(collector.rejected, prometheus.CounterValue, float64(stats.Rejected))
}
