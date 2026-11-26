package main

// tracing.go — трассировка OpenTelemetry.
// Спан на каждый вызов инструмента (tools/call) и вложенные спаны на шаги проверки.

import (
	"context"
	"net/http"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

var tracer = otel.Tracer("open5gs-mcp")

// initTracing настраивает отправку трасс по OTLP/HTTP. Адрес и имя сервиса берутся из
// OTEL_EXPORTER_OTLP_ENDPOINT и OTEL_SERVICE_NAME. Возвращает функцию, дописывающую трассы при выходе.
func initTracing(ctx context.Context) (func(context.Context) error, error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return tp.Shutdown, nil
}

// traceMCP — middleware MCP-сервера: на каждый tools/call открывает спан "tools/call <инструмент>",
// продолжая трассу клиента, если тот прислал traceparent.
func traceMCP(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil {
			return next(ctx, method, req) // остальные методы (initialize, tools/list) не трассируем
		}

		prop := otel.GetTextMapPropagator()
		if call.Extra != nil && call.Extra.Header != nil {
			ctx = prop.Extract(ctx, propagation.HeaderCarrier(call.Extra.Header))
		}
		meta := propagation.MapCarrier{}
		for k, v := range call.Params.GetMeta() {
			if s, ok := v.(string); ok {
				meta[k] = s
			}
		}
		ctx = prop.Extract(ctx, meta)

		ctx, span := tracer.Start(ctx, method+" "+call.Params.Name,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(
				attribute.String("mcp.method.name", method),
				attribute.String("gen_ai.tool.name", call.Params.Name),
				attribute.String("mcp.session.id", call.Session.ID()),
			))
		defer span.End()

		res, err := next(ctx, method, req)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		} else if r, ok := res.(*mcp.CallToolResult); ok && r.IsError {
			span.SetStatus(codes.Error, "tool returned error")
		}
		return res, err
	}
}

// injectTrace пишет traceparent текущего спана в исходящий запрос к агенту хоста.
func injectTrace(ctx context.Context, h http.Header) {
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(h))
}

// extractTrace продолжает трассу вызывающего процесса, если запрос принёс traceparent.
func extractTrace(ctx context.Context, h http.Header) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, propagation.HeaderCarrier(h))
}

// step открывает вложенный спан для шага; end закрывает его и отмечает ошибку.
func step(ctx context.Context, name string) (context.Context, func(error)) {
	ctx, span := tracer.Start(ctx, name)
	return ctx, func(err error) {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}
}

// component — спан-отметка с результатом проверки одного компонента: красный, если он down.
func component(ctx context.Context, c Component) {
	_, span := tracer.Start(ctx, "check "+c.Name,
		trace.WithAttributes(attribute.String("state", c.State), attribute.String("detail", c.Detail)))
	if c.State != "up" {
		span.SetStatus(codes.Error, c.Detail)
	}
	span.End()
}
