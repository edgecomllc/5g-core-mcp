package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type Input struct {
	Source string `json:"source,omitempty" jsonschema:"where to look: processes (default) or docker"`
}

type Output struct {
	Summary    string      `json:"summary"`
	Source     string      `json:"source"`
	AllUp      bool        `json:"all_up"`
	Up         int         `json:"up"`
	Down       int         `json:"down"`
	Components []Component `json:"components"`
}

func Status(ctx context.Context, req *mcp.CallToolRequest, in Input) (*mcp.CallToolResult, Output, error) {
	src := in.Source
	socket := os.Getenv("PROBE_SOCKET")
	if socket != "" {
		if src != "" && src != "docker" {
			return nil, Output{}, fmt.Errorf("с агентом хоста используется source=docker")
		}
		src = "docker"
	}
	if src == "" {
		src = "processes"
	}
	var comps []Component
	var err error
	switch src {
	case "processes":
		comps, err = checkProcesses(ctx)
	case "docker":
		if socket == "" {
			comps, err = checkDocker(ctx)
		} else {
			err = requestProbe(ctx, socket, http.MethodGet, "/v1/status", &comps)
		}
	default:
		err = fmt.Errorf("неизвестный source %q: допустимо processes или docker", src)
	}
	if err != nil {
		return nil, Output{}, err
	}

	out := Output{Source: src, Components: comps}
	var down []string
	for _, c := range comps {
		if c.State == "up" {
			out.Up++
		} else {
			out.Down++
			down = append(down, c.Name)
		}
	}
	out.AllUp = out.Down == 0
	out.Summary = fmt.Sprintf("Open5GS (%s): %d up, %d down", src, out.Up, out.Down)
	if len(down) > 0 {
		out.Summary += ". Не работают: " + strings.Join(down, ", ")
	}

	// итог проверки — в спан вызова: в Jaeger он красный, если что-то down
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.Int("open5gs.up", out.Up), attribute.Int("open5gs.down", out.Down))
	if !out.AllUp {
		span.SetStatus(codes.Error, out.Summary)
	}
	return nil, out, nil
}

// requireToken пропускает только запросы с действующим токеном: Authorization: Bearer <токен> (tokens.go).
func requireToken(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, err := checkToken(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), token)
		if err != nil {
			log.Printf("отказ %s: %v", r.RemoteAddr, err)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Mcp-Session-Id") == "" { // первый запрос сессии — пишем в лог, кто подключился
			log.Printf("подключение: %s с %s", name, r.RemoteAddr)
		}
		next.ServeHTTP(w, r)
	})
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "token" { // управление токенами: open5gs-mcp token ...
		if err := tokenCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	addr := flag.String("http", "", "адрес для HTTP, например 0.0.0.0:8765; без флага — stdio")
	hostProbe := flag.String("host-probe", "", "запустить агент на Unix-сокете (на хосте)")
	versionFlag := flag.String("version", "", "версия API в URL, например v1; по умолчанию MCP_VERSION или v1")
	flag.Parse()

	if *hostProbe != "" {
		log.Fatal(serveHostProbe(*hostProbe))
	}

	version := *versionFlag
	if version == "" {
		version = os.Getenv("MCP_VERSION")
	}
	if version == "" {
		version = "v1"
	}
	mcpPath, err := mcpVersionPath(version)
	if err != nil {
		log.Fatal(err)
	}

	socket := os.Getenv("PROBE_SOCKET")
	var opts *mcp.ServerOptions
	if socket != "" {
		opts = &mcp.ServerOptions{Instructions: subscriberInstructions}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "open5gs-mcp", Version: version}, opts)
	registerTools(server, socket)

	shutdown, err := initTracing(context.Background()) // tracing.go
	if err != nil {
		log.Fatal(err)
	}
	server.AddReceivingMiddleware(traceMCP)

	if *addr == "" {
		err := server.Run(context.Background(), &mcp.StdioTransport{})
		shutdown(context.Background())
		if err != nil {
			log.Fatal(err)
		}
		return
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	mux := http.NewServeMux()
	mux.Handle(mcpPath, requireToken(os.Getenv("MCP_TOKEN"), handler))
	log.Printf("open5gs-mcp %s: http://%s%s", version, *addr, mcpPath)
	httpServer := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(httpServer.ListenAndServe())
}

// registerTools подключает все инструменты этого процесса.
// Бэкап вызывает docker здесь. Ping и абоненты ходят в агент хоста, поэтому без сокета их нет.
func registerTools(server *mcp.Server, socket string) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "open5gs_status",
		Description: "Проверяет, какие компоненты ядра Open5GS работают (up) и какие нет (down). Только чтение.",
	}, Status)
	registerBackupTools(server)
	if socket != "" {
		registerProbeTool(server, socket)
		registerSubscriberTools(server, socket)
	}
    registerLogTools(server, socket)                   // nf_logs (logs.go): на хосте сам, в контейнере через агента
	registerFindTools(server, socket) // find_subscriber (finder.go)
}

var mcpVersionPattern = regexp.MustCompile(`^v[1-9][0-9]*$`)

// mcpVersionPath — путь одной версии. У каждой запущенной версии свой путь, токен общий.
func mcpVersionPath(version string) (string, error) {
	if !mcpVersionPattern.MatchString(version) {
		return "", fmt.Errorf("версия %q: нужна форма v1, v2, …", version)
	}
	return "/" + version + "/mcp", nil
}
