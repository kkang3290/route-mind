package redis

import (
	"fmt"
	"io"
)

// WriteMetrics emits per-process counters with fixed-cardinality labels. These
// are local observations, not replicated gauges that should be summed twice.
func (c *Coordinator) WriteMetrics(w io.Writer) {
	var sum Metrics
	add := func(m *Metrics) {
		sum.Operations.Add(m.Operations.Load())
		sum.Errors.Add(m.Errors.Load())
		sum.Nanoseconds.Add(m.Nanoseconds.Load())
		sum.RateDenied.Add(m.RateDenied.Load())
		sum.CapacityDenied.Add(m.CapacityDenied.Load())
		sum.CircuitDenied.Add(m.CircuitDenied.Load())
		sum.LeaseLost.Add(m.LeaseLost.Load())
		sum.Probes.Add(m.Probes.Load())
	}
	add(&c.Metrics)
	for _, shard := range c.shards {
		add(&shard.Metrics)
	}
	m := &sum
	_, _ = fmt.Fprintf(w, "# TYPE route_mind_coordination_operations_total counter\nroute_mind_coordination_operations_total %d\n# TYPE route_mind_coordination_errors_total counter\nroute_mind_coordination_errors_total %d\n# TYPE route_mind_coordination_duration_seconds_sum counter\nroute_mind_coordination_duration_seconds_sum %g\n# TYPE route_mind_coordination_lease_lost_total counter\nroute_mind_coordination_lease_lost_total %d\n# TYPE route_mind_coordination_half_open_probes_total counter\nroute_mind_coordination_half_open_probes_total %d\n", m.Operations.Load(), m.Errors.Load(), float64(m.Nanoseconds.Load())/1e9, m.LeaseLost.Load(), m.Probes.Load())
	_, _ = fmt.Fprintf(w, "# TYPE route_mind_coordination_rejections_total counter\nroute_mind_coordination_rejections_total{reason=\"principal\"} %d\nroute_mind_coordination_rejections_total{reason=\"capacity\"} %d\nroute_mind_coordination_rejections_total{reason=\"circuit\"} %d\n", m.RateDenied.Load(), m.CapacityDenied.Load(), m.CircuitDenied.Load())
}
