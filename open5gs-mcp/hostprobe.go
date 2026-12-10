package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var labServices = []string{"mongodb", "nrf", "scp", "amf", "smf", "eupf", "ausf", "udm", "udr", "pcf", "nssf", "bsf"}

type probeConfig struct {
	project, network, upf, smf, iface string
}

type containerNetwork struct {
	ID      string
	Project string
	Name    string
	PID     int
	Started string
	Network string
	IPv4    string
}

type ProbeResult struct {
	Container string `json:"container"`
	ID        string `json:"container_id"`
	Namespace string `json:"network_namespace"`
	Interface string `json:"interface"`
	Source    string `json:"source_ip"`
	Peer      string `json:"peer_ip"`
	Addresses string `json:"addresses"`
	Route     string `json:"route"`
	Reachable bool   `json:"reachable"`
	Ping      string `json:"ping_output"`
}

func inspectProbeContainer(ctx context.Context, name, network string) (containerNetwork, error) {
	template := fmt.Sprintf(`{"ID":{{json .Id}},"Project":{{json (index .Config.Labels "com.docker.compose.project")}},"Name":{{json .Name}},"PID":{{.State.Pid}},"Started":{{json .State.StartedAt}},"Network":{{with index .NetworkSettings.Networks %q}}{{json .NetworkID}}{{else}}""{{end}},"IPv4":{{with index .NetworkSettings.Networks %q}}{{json .IPAddress}}{{else}}""{{end}}}`, network, network)
	output, err := exec.CommandContext(ctx, "/usr/bin/docker", "inspect", "--type", "container", "--format", template, name).Output()
	if err != nil {
		return containerNetwork{}, fmt.Errorf("docker inspect %s: %w", name, err)
	}
	var result containerNetwork
	if err := json.Unmarshal(output, &result); err != nil {
		return result, fmt.Errorf("декодирование Docker inspect: %w", err)
	}
	return result, nil
}

func withinNetNS(ctx context.Context, ns *os.File, binary string, args ...string) ([]byte, error) {
	base := []string{"--net=/proc/self/fd/3", "--", binary}
	cmd := exec.CommandContext(ctx, "/usr/bin/nsenter", append(base, args...)...)
	cmd.ExtraFiles = []*os.File{ns}
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	return cmd.CombinedOutput()
}

func (c probeConfig) ping(ctx context.Context) (ProbeResult, error) {
	upf, err := inspectProbeContainer(ctx, c.upf, c.network)
	if err != nil {
		return ProbeResult{}, err
	}
	peer, err := inspectProbeContainer(ctx, c.smf, c.network)
	if err != nil {
		return ProbeResult{}, err
	}
	source, sourceErr := netip.ParseAddr(upf.IPv4)
	target, targetErr := netip.ParseAddr(peer.IPv4)
	if upf.Project != c.project || peer.Project != c.project || upf.PID < 2 || peer.PID < 2 ||
		upf.Network == "" || upf.Network != peer.Network || upf.ID == peer.ID ||
		sourceErr != nil || targetErr != nil || !source.Is4() || !target.Is4() ||
		!source.IsGlobalUnicast() || !target.IsGlobalUnicast() || source == target {
		return ProbeResult{}, errors.New("UPF и SMF должны работать в указанном Compose-проекте и одной Docker-сети с различными IPv4-адресами")
	}

	ns, err := os.Open("/proc/" + strconv.Itoa(upf.PID) + "/ns/net")
	if err != nil {
		return ProbeResult{}, fmt.Errorf("открытие сетевого пространства UPF: %w", err)
	}
	defer ns.Close()
	current, err := inspectProbeContainer(ctx, upf.ID, c.network)
	if err != nil {
		return ProbeResult{}, err
	}
	if current != upf {
		return ProbeResult{}, errors.New("контейнер UPF изменился во время проверки; повторите запрос")
	}
	namespace, err := os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(ns.Fd()), 10))
	if err != nil {
		return ProbeResult{}, fmt.Errorf("определение идентификатора сетевого пространства UPF: %w", err)
	}

	addresses, err := withinNetNS(ctx, ns, "/usr/sbin/ip", "-o", "-4", "address", "show", "dev", c.iface)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("чтение адресов интерфейса UPF: %w: %s", err, addresses)
	}
	var hasSource bool
	for _, field := range strings.Fields(string(addresses)) {
		if prefix, err := netip.ParsePrefix(field); err == nil && prefix.Addr() == source {
			hasSource = true
			break
		}
	}
	if !hasSource {
		return ProbeResult{}, fmt.Errorf("адрес UPF %s отсутствует на интерфейсе %s", source, c.iface)
	}
	route, err := withinNetNS(ctx, ns, "/usr/sbin/ip", "-4", "route", "get", target.String(), "from", source.String(), "oif", c.iface)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("проверка маршрута UPF → SMF: %w: %s", err, route)
	}
	output, err := withinNetNS(ctx, ns, "/usr/bin/ping", "-4", "-n", "-I", c.iface, "-c", "2", "-W", "1", "-w", "4", target.String())
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !bytes.Contains(output, []byte("packet loss")) {
			return ProbeResult{}, fmt.Errorf("выполнение ping из UPF: %w: %s", err, output)
		}
	}
	header, _, _ := strings.Cut(string(output), "\n")
	if !strings.Contains(header, " from "+source.String()+" ") {
		return ProbeResult{}, fmt.Errorf("ping не подтвердил ожидаемый исходный IPv4 %s: %s", source, header)
	}
	return ProbeResult{
		Container: strings.TrimPrefix(upf.Name, "/"), ID: upf.ID, Namespace: namespace,
		Interface: c.iface, Source: source.String(), Peer: target.String(),
		Addresses: strings.TrimSpace(string(addresses)), Route: strings.TrimSpace(string(route)),
		Reachable: err == nil, Ping: strings.TrimSpace(string(output)),
	}, nil
}

func (c probeConfig) status(ctx context.Context) ([]Component, error) {
	output, err := exec.CommandContext(ctx, "/usr/bin/docker", "ps", "-a",
		"--filter", "label=com.docker.compose.project="+c.project,
		"--format", "{{.Label \"com.docker.compose.service\"}}\t{{.State}}\t{{.Status}}").Output()
	if err != nil {
		return nil, fmt.Errorf("получение состояния Compose: %w", err)
	}
	components := dockerComponents(output, labServices)
	for i := range components {
		detail := components[i].Detail
		if strings.HasSuffix(detail, "(unhealthy)") || strings.HasSuffix(detail, "(health: starting)") {
			components[i].State = "down"
		}
	}
	return components, nil
}

func serveHostProbe(socket string) error {
	cfg := probeConfig{
		project: os.Getenv("CORE_COMPOSE_PROJECT"),
		network: os.Getenv("CORE_DOCKER_NETWORK"),
		upf:     os.Getenv("UPF_CONTAINER"), smf: os.Getenv("SMF_CONTAINER"), iface: os.Getenv("UPF_INTERFACE"),
	}
	for _, value := range []string{cfg.project, cfg.network, cfg.upf, cfg.smf, cfg.iface} {
		if value == "" || strings.HasPrefix(value, "-") || strings.ContainsAny(value, " \r\n\t/") {
			return errors.New("нужны корректные CORE_COMPOSE_PROJECT, CORE_DOCKER_NETWORK, UPF_CONTAINER, SMF_CONTAINER и UPF_INTERFACE")
		}
	}
	if !filepath.IsAbs(socket) {
		return errors.New("путь сокета должен быть абсолютным")
	}
	shutdown, err := initTracing(context.Background())
	if err != nil {
		return err
	}
	defer shutdown(context.Background())
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(socket, 0660); err != nil {
		return err
	}

	mux := http.NewServeMux()
	active := make(chan struct{}, 1)
	wrap := func(fn func(context.Context) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "" || r.ContentLength != 0 {
				http.Error(w, "request parameters are not accepted", http.StatusBadRequest)
				return
			}
			select {
			case active <- struct{}{}:
				defer func() { <-active }()
			default:
				http.Error(w, "host probe busy; retry later", http.StatusTooManyRequests)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
			defer cancel()
			result, err := fn(ctx)
			if err != nil {
				log.Print(err)
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(result); err != nil {
				log.Print(err)
			}
		}
	}
	mux.HandleFunc("GET /v1/status", wrap(func(ctx context.Context) (any, error) { return cfg.status(ctx) }))
	mux.HandleFunc("POST /v1/ping", wrap(func(ctx context.Context) (any, error) { return cfg.ping(ctx) }))
	mux.HandleFunc("POST /v1/subscribers", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			http.Error(w, "request parameters are not accepted", http.StatusBadRequest)
			return
		}
		select {
		case active <- struct{}{}:
			defer func() { <-active }()
		default:
			http.Error(w, "host probe busy; retry later", http.StatusTooManyRequests)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		cfg.subscriberHTTP(w, r.WithContext(ctx))
	})
	mux.HandleFunc("POST /v1/logs", func(w http.ResponseWriter, r *http.Request) {
		select {
		case active <- struct{}{}:
			defer func() { <-active }()
		default:
			http.Error(w, "host probe busy; retry later", http.StatusTooManyRequests)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		cfg.logsHTTP(w, r.WithContext(ctx))
	})
	server := &http.Server{
		Handler: mux, ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 30 * time.Second,
		IdleTimeout: 10 * time.Second, MaxHeaderBytes: 4096,
	}
	mux.HandleFunc("POST /v1/find", func(w http.ResponseWriter, r *http.Request) {
		select {
		case active <- struct{}{}:
			defer func() { <-active }()
		default:
			http.Error(w, "host probe busy; retry later", http.StatusTooManyRequests)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		cfg.findHTTP(w, r.WithContext(ctx))
	})
	log.Printf("host probe: %s", socket)
	return server.Serve(listener)
}

func requestProbe(ctx context.Context, socket, method, path string, output any) error {
	status, body, err := callProbe(ctx, socket, method, path, nil, 14*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("агент хоста вернул HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	return json.Unmarshal(body, output)
}

func callProbe(ctx context.Context, socket, method, path string, body []byte, timeout time.Duration) (int, []byte, error) {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}
	client := &http.Client{Transport: transport, Timeout: timeout}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://host-probe"+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	injectTrace(ctx, req.Header)
	response, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("соединение с агентом хоста: %w", err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return 0, nil, fmt.Errorf("соединение с агентом хоста: %w", err)
	}
	return response.StatusCode, payload, nil
}

func registerProbeTool(server *mcp.Server, socket string) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "open5gs_upf_ping", Description: "Проверяет ICMP-связность от настроенного интерфейса UPF до SMF: два пакета через агент хоста.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ NoArgs) (*mcp.CallToolResult, ProbeResult, error) {
		var result ProbeResult
		err := requestProbe(ctx, socket, http.MethodPost, "/v1/ping", &result)
		return nil, result, err
	})
}
