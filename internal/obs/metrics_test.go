package obs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestFuncCollector(t *testing.T) {
	fail := false
	c := NewFuncCollector("test", []GaugeDef{{Name: "x_jobs", Help: "h", Labels: []string{"kind"}}},
		func(context.Context) ([]Sample, error) {
			if fail {
				return nil, errors.New("db down")
			}
			return []Sample{{Name: "x_jobs", Labels: []string{"search"}, Value: 3}, {Name: "unknown", Value: 1}}, nil
		})
	reg := prometheus.NewRegistry()
	reg.MustRegister(c)
	want := "# HELP x_jobs h\n# TYPE x_jobs gauge\nx_jobs{kind=\"search\"} 3\n"
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "x_jobs"); err != nil {
		t.Error(err)
	}
	fail = true
	if n, _ := testutil.GatherAndCount(reg, "x_jobs"); n != 0 {
		t.Errorf("failed read reported %d samples", n)
	}
	if v := testutil.ToFloat64(c.errs); v != 1 {
		t.Errorf("scrape errors = %v", v)
	}
}

func TestHTTPMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewHTTPMetrics(reg)
	m.Observe("GET /{cfg}/stream/{type}/{id}", 200, 3*time.Millisecond)
	m.Observe("", 404, time.Millisecond)
	var nilM *HTTPMetrics
	nilM.Observe("x", 200, 0) // must not panic
	if n := testutil.CollectAndCount(m.latency); n != 2 {
		t.Errorf("series = %d", n)
	}
	if n, _ := testutil.GatherAndCount(reg, "tordex_http_request_duration_seconds"); n != 2 {
		t.Errorf("registered series = %d", n)
	}
}
