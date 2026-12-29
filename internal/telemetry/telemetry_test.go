package telemetry

import (
	"context"
	"net"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	metricsv1 "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

type metricSink struct {
	metricsv1.UnimplementedMetricsServiceServer
	requests chan *metricsv1.ExportMetricsServiceRequest
	stall    bool
}

func (s *metricSink) Export(ctx context.Context, req *metricsv1.ExportMetricsServiceRequest) (*metricsv1.ExportMetricsServiceResponse, error) {
	s.requests <- req
	if s.stall {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	return &metricsv1.ExportMetricsServiceResponse{}, nil
}

type traceSink struct {
	tracev1.UnimplementedTraceServiceServer
	requests chan *tracev1.ExportTraceServiceRequest
}

func (s *traceSink) Export(_ context.Context, req *tracev1.ExportTraceServiceRequest) (*tracev1.ExportTraceServiceResponse, error) {
	s.requests <- req
	return &tracev1.ExportTraceServiceResponse{}, nil
}

func TestShutdownFlushesBothSignals(t *testing.T) {
	for _, stall := range []bool{false, true} {
		name := "healthy exporters"
		if stall {
			name = "stalled metrics and healthy traces"
		}
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server := grpc.NewServer()
			metrics := &metricSink{requests: make(chan *metricsv1.ExportMetricsServiceRequest, 8), stall: stall}
			traces := &traceSink{requests: make(chan *tracev1.ExportTraceServiceRequest, 8)}
			metricsv1.RegisterMetricsServiceServer(server, metrics)
			tracev1.RegisterTraceServiceServer(server, traces)
			go server.Serve(listener)
			t.Cleanup(server.Stop)

			t.Setenv("OTEL_SDK_DISABLED", "false")
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+listener.Addr().String())
			t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://"+listener.Addr().String())
			t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://"+listener.Addr().String())
			// Keep the span queued until shutdown instead of exporting on a timer.
			t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "60000")
			oldMeter, oldTracer, oldPropagator := otel.GetMeterProvider(), otel.GetTracerProvider(), otel.GetTextMapPropagator()
			t.Cleanup(func() {
				otel.SetMeterProvider(oldMeter)
				otel.SetTracerProvider(oldTracer)
				otel.SetTextMapPropagator(oldPropagator)
			})
			stop, err := Setup(t.Context(), "postgres")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				_ = stop(ctx)
			})
			counter, err := otel.Meter("shutdown-test").Int64Counter("shutdown.test")
			if err != nil {
				t.Fatal(err)
			}
			counter.Add(t.Context(), 1)
			_, span := otel.Tracer("shutdown-test").Start(t.Context(), "queued-span")
			span.End()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			err = stop(ctx)
			if (err != nil) != stall {
				t.Fatalf("shutdown error = %v, want error: %t", err, stall)
			}
			select {
			case request := <-metrics.requests:
				found := false
				for _, resource := range request.ResourceMetrics {
					for _, scope := range resource.ScopeMetrics {
						for _, metric := range scope.Metrics {
							found = found || metric.Name == "shutdown.test"
						}
					}
				}
				if !found {
					t.Error("shutdown did not export the recorded metric")
				}
			default:
				t.Error("shutdown did not attempt metric export")
			}
			select {
			case request := <-traces.requests:
				found := false
				for _, resource := range request.ResourceSpans {
					for _, scope := range resource.ScopeSpans {
						for _, span := range scope.Spans {
							found = found || span.Name == "queued-span"
						}
					}
				}
				if !found {
					t.Error("shutdown did not export the queued span")
				}
			default:
				t.Error("shutdown did not export traces while metrics were stalled")
			}
		})
	}
}
