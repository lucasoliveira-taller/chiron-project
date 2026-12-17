package app

import (
	"slices"
	"testing"
)

func TestNewCollectors(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want []string
	}{
		{"no PROMETHEUS_URL", Config{}, nil},
		{"PROMETHEUS_URL set", Config{PrometheusURL: "http://prometheus:9090"}, []string{"prometheus"}},
		{"both URLs set", Config{LokiURL: "http://loki:3100", PrometheusURL: "http://prometheus:9090"}, []string{"loki", "prometheus"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, c := range newCollectors(tt.cfg) {
				got = append(got, c.Name())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("collectors = %v, want %v", got, tt.want)
			}
		})
	}
}
