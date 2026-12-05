package obs

import (
	"bufio"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

var stepBuckets = []float64{.1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120}

// Metrics holds the Prometheus metrics of the observers that write to it
// and serves them in the text exposition format.
type Metrics struct {
	tokens     *family
	steps      *family
	stepDur    *family
	toolCalls  *family
	failovers  *family
	guardrails *family
	approvals  *family
	stops      *family

	all []*family
}

// discard has nil families, which record nothing.
var discard = &Metrics{}

// NewMetrics returns an empty metric set. Pass it to NewObserver with
// WithMetrics, and serve it or append it to another exposition with
// WriteTo.
func NewMetrics() *Metrics {
	m := &Metrics{}
	add := func(f *family) *family { m.all = append(m.all, f); return f }
	m.tokens = add(newFamily("fletch_ai_tokens_total", "Model tokens used, by kind: input, output, cache_read, cache_write, reasoning.", "counter", nil, "provider", "model", "kind"))
	m.steps = add(newFamily("fletch_ai_steps_total", "Model calls made, by outcome.", "counter", nil, "provider", "model", "status"))
	m.stepDur = add(newFamily("fletch_ai_step_duration_seconds", "Time a model call took.", "histogram", stepBuckets, "provider", "model"))
	m.toolCalls = add(newFamily("fletch_ai_tool_calls_total", "Tool calls run, by outcome: ok, tool_error, or error.", "counter", nil, "tool", "status"))
	m.failovers = add(newFamily("fletch_ai_failovers_total", "Switches to a fallback model.", "counter", nil, "from", "to"))
	m.guardrails = add(newFamily("fletch_ai_guardrail_trips_total", "Steps a guardrail refused.", "counter", nil))
	m.approvals = add(newFamily("fletch_ai_approvals_total", "Tool approvals, by outcome: requested, approved, or rejected.", "counter", nil, "outcome"))
	m.stops = add(newFamily("fletch_ai_stops_total", "Runs stopped by middleware, such as a budget.", "counter", nil))
	return m
}

// ServeHTTP writes the metrics in the Prometheus text format.
func (m *Metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = m.WriteTo(w)
}

// WriteTo writes the metrics in the Prometheus text format.
func (m *Metrics) WriteTo(w io.Writer) (int64, error) {
	cw := &countWriter{w: w}
	bw := bufio.NewWriter(cw)
	for _, f := range m.all {
		f.write(bw)
	}
	err := bw.Flush()
	return cw.n, err
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// family is one metric name with its label sets.
type family struct {
	name, help, typ string
	labels          []string
	buckets         []float64

	mu     sync.Mutex
	series map[string]*series
}

type series struct {
	values []string
	value  float64
	counts []uint64 // per bucket, not cumulative
	sum    float64
	count  uint64
}

func newFamily(name, help, typ string, buckets []float64, labels ...string) *family {
	return &family{name: name, help: help, typ: typ, labels: labels, buckets: buckets, series: map[string]*series{}}
}

func (f *family) get(values []string) *series {
	key := strings.Join(values, "\xff")
	s := f.series[key]
	if s == nil {
		s = &series{values: values}
		if f.buckets != nil {
			s.counts = make([]uint64, len(f.buckets))
		}
		f.series[key] = s
	}
	return s
}

func (f *family) add(v float64, values ...string) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.get(values).value += v
	f.mu.Unlock()
}

func (f *family) observe(v float64, values ...string) {
	if f == nil {
		return
	}
	f.mu.Lock()
	s := f.get(values)
	if i, _ := slices.BinarySearch(f.buckets, v); i < len(s.counts) {
		s.counts[i]++
	}
	s.sum += v
	s.count++
	f.mu.Unlock()
}

func (f *family) write(w *bufio.Writer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _ = w.WriteString("# HELP " + f.name + " " + f.help + "\n")
	_, _ = w.WriteString("# TYPE " + f.name + " " + f.typ + "\n")
	keys := make([]string, 0, len(f.series))
	for k := range f.series {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		s := f.series[k]
		if f.typ != "histogram" {
			writeSample(w, f.name, f.labels, s.values, "", "", s.value)
			continue
		}
		var cum uint64
		for i, b := range f.buckets {
			cum += s.counts[i]
			writeSample(w, f.name+"_bucket", f.labels, s.values, "le", formatFloat(b), float64(cum))
		}
		writeSample(w, f.name+"_bucket", f.labels, s.values, "le", "+Inf", float64(s.count))
		writeSample(w, f.name+"_sum", f.labels, s.values, "", "", s.sum)
		writeSample(w, f.name+"_count", f.labels, s.values, "", "", float64(s.count))
	}
}

func writeSample(w *bufio.Writer, name string, labels, values []string, extraName, extraValue string, v float64) {
	_, _ = w.WriteString(name)
	if len(labels) > 0 || extraName != "" {
		_ = w.WriteByte('{')
		for i, l := range labels {
			if i > 0 {
				_ = w.WriteByte(',')
			}
			_, _ = w.WriteString(l + `="` + escapeLabel(values[i]) + `"`)
		}
		if extraName != "" {
			if len(labels) > 0 {
				_ = w.WriteByte(',')
			}
			_, _ = w.WriteString(extraName + `="` + extraValue + `"`)
		}
		_ = w.WriteByte('}')
	}
	_ = w.WriteByte(' ')
	_, _ = w.WriteString(formatFloat(v))
	_ = w.WriteByte('\n')
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escapeLabel(s string) string { return labelEscaper.Replace(s) }

func formatFloat(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
