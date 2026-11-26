package main

// Subscriber tools match lab/mcp/server.py. The MCP process never opens MongoDB:
// it asks the host probe, which finds the lab's mongodb container and runs the
// fixed script below. Values travel in base64 environment variables so the
// script text cannot change with the request.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const subscriberInstructions = "Checks the Open5GS lab and manages its subscribers. A subscriber is identified by its IMSI. " +
	"Changes apply from a UE's next registration. Each start of the mongodb container loads test subscribers " +
	"999700000000101 through 999700000000120; any other subscriber is gone after that restart. " +
	"The lab's default UE (ueransim/ue.yaml) has IMSI 999700000000001, " +
	"K 465B5CE8B199B49FAA5F0A2EE238A6BC and OPc E8ED289DEBA952E4283B54E88E6183CA."

const odbDescription = "Operator-Determined-Barring: " +
	"0 = All Packet Oriented Services Barred, " +
	"1 = Roamer Access HPLMN-AP Barred, " +
	"2 = Roamer Access to VPLMN-AP Barred, " +
	"3 = Barring of all outgoing calls, " +
	"4 = Barring of all outgoing international calls, " +
	"5 = Barring of all outgoing international calls except those directed to the home PLMN country, " +
	"6 = Barring of all outgoing inter-zonal calls, " +
	"7 = Barring of all outgoing inter-zonal calls except those directed to the home PLMN country, " +
	"8 = Barring of all outgoing international calls except those directed to the home PLMN country " +
	"and Barring of all outgoing inter-zonal calls"

const subscriberJS = `
function env(name) {
  const raw = process.env[name];
  if (raw === undefined) return undefined;
  return Buffer.from(raw, "base64").toString("utf8");
}

function jsonable(value) {
  if (value instanceof ObjectId) return value.toHexString();
  if (Array.isArray(value)) return value.map(jsonable);
  if (value && typeof value === "object") {
    const out = {};
    for (const key of Object.keys(value)) out[key] = jsonable(value[key]);
    return out;
  }
  return value;
}

function fail(code, message) {
  print(JSON.stringify({ error: message }));
  quit(code);
}

const op = env("OP");
const imsi = env("IMSI");

if (op === "get") {
  const doc = db.subscribers.findOne({ imsi: imsi });
  if (!doc) fail(2, "No subscriber with IMSI " + imsi);
  print(JSON.stringify(jsonable(doc)));
} else if (op === "delete") {
  const deleted = db.subscribers.deleteMany({ imsi: imsi }).deletedCount;
  if (!deleted) fail(2, "No subscriber with IMSI " + imsi);
  print(JSON.stringify({ deleted: imsi }));
} else if (op === "set_status") {
  const status = Number(env("STATUS"));
  const odb = Number(env("ODB"));
  const updated = db.subscribers.updateOne(
    { imsi: imsi },
    { $set: { subscriber_status: status, operator_determined_barring: odb } }
  );
  if (!updated.matchedCount) fail(2, "No subscriber with IMSI " + imsi);
  print(JSON.stringify(jsonable(db.subscribers.findOne({ imsi: imsi }))));
} else if (op === "add") {
  if (db.subscribers.findOne({ imsi: imsi }, { _id: 1 })) fail(3, "A subscriber with IMSI " + imsi + " already exists");
  const bitrate = { downlink: { value: 1000000000, unit: 0 }, uplink: { value: 1000000000, unit: 0 } };
  const session = {
    name: env("DNN"),
    type: 3,
    qos: { index: 9, arp: { priority_level: 8, pre_emption_capability: 1, pre_emption_vulnerability: 2 } },
    ambr: { downlink: { value: 1000000000, unit: 0 }, uplink: { value: 1000000000, unit: 0 } },
    pcc_rule: [],
    _id: new ObjectId(),
  };
  const slice = { sst: Number(env("SST")), default_indicator: true, session: [session], _id: new ObjectId() };
  const sd = env("SD");
  if (sd !== undefined) slice.sd = sd;
  const document = {
    schema_version: 1,
    imsi: imsi,
    msisdn: [],
    imeisv: [],
    mme_host: [],
    mm_realm: [],
    purge_flag: [],
    slice: [slice],
    security: { k: env("K"), op: null, opc: env("OPC"), amf: "8000" },
    ambr: bitrate,
    access_restriction_data: 32,
    network_access_mode: 0,
    subscriber_status: 0,
    operator_determined_barring: 0,
    subscribed_rau_tau_timer: 12,
    __v: 0,
  };
  db.subscribers.insertOne(document);
  print(JSON.stringify(jsonable(document)));
} else if (op === "list") {
  // Page by IMSI. Open5GS indexes imsi, so each page is a short range read
  // even when the collection holds hundreds of thousands of subscribers.
  // One extra document tells us whether another page exists; it is not returned.
  const limit = Number(env("LIMIT"));
  if (!Number.isInteger(limit) || limit < 1 || limit > 100) fail(1, "invalid limit");
  const after = env("AFTER");
  const query = {};
  if (after !== undefined) query.imsi = { $gt: after };
  const total = db.subscribers.countDocuments();
  const rows = db.subscribers.find(
    query,
    { imsi: 1, subscriber_status: 1, operator_determined_barring: 1, msisdn: 1, slice: 1 }
  ).sort({ imsi: 1 }).limit(limit + 1).toArray();
  let next = null;
  if (rows.length > limit) {
    rows.length = limit;
    next = rows[rows.length - 1].imsi;
  }
  const subscribers = rows.map((doc) => {
    const sessions = [];
    for (const sl of doc.slice || []) {
      for (const sess of sl.session || []) {
        if (sess && sess.name) sessions.push(sess.name);
      }
    }
    return {
      imsi: doc.imsi,
      subscriber_status: doc.subscriber_status,
      operator_determined_barring: doc.operator_determined_barring,
      msisdn: doc.msisdn || [],
      sessions: sessions,
    };
  });
  print(JSON.stringify({ total: total, subscribers: subscribers, next: next }));
} else {
  fail(1, "unknown subscriber operation");
}
`

var (
	imsiPattern        = regexp.MustCompile(`^[0-9]{6,15}$`)
	hex32Pattern       = regexp.MustCompile(`^[0-9A-Fa-f]{32}$`)
	sdPattern          = regexp.MustCompile(`^[0-9A-Fa-f]{6}$`)
	envArgPattern      = regexp.MustCompile(`^[A-Z]+=[A-Za-z0-9+/=]+$`)
	containerIDPattern = regexp.MustCompile(`^[0-9a-f]{12,64}$`)
)

type subscriberError struct {
	status int
	msg    string
}

func (e *subscriberError) Error() string { return e.msg }

func reject(status int, msg string) error {
	return &subscriberError{status: status, msg: msg}
}

type subscriberCall struct {
	Op     string  `json:"op"`
	IMSI   string  `json:"imsi"`
	K      string  `json:"k,omitempty"`
	OPC    string  `json:"opc,omitempty"`
	DNN    string  `json:"dnn,omitempty"`
	SST    *int    `json:"sst,omitempty"`
	SD     *string `json:"sd,omitempty"`
	Status *int    `json:"subscriber_status,omitempty"`
	ODB    *int    `json:"operator_determined_barring,omitempty"`
	After  *string `json:"after,omitempty"`
	Limit  *int    `json:"limit,omitempty"`
}

const (
	listSubscribersDefaultLimit = 100
	listSubscribersMaxLimit     = 100
)

func validateSubscriber(call *subscriberCall) error {
	switch call.Op {
	case "add", "get", "set_status", "delete", "list":
	default:
		return reject(http.StatusBadRequest, "unknown subscriber operation")
	}
	if call.Op == "list" {
		if call.IMSI != "" || call.K != "" || call.OPC != "" || call.DNN != "" || call.SST != nil || call.SD != nil || call.Status != nil || call.ODB != nil {
			return reject(http.StatusBadRequest, "unexpected subscriber fields")
		}
		if call.After != nil && !imsiPattern.MatchString(*call.After) {
			return reject(http.StatusBadRequest, "invalid IMSI")
		}
		if call.Limit == nil {
			limit := listSubscribersDefaultLimit
			call.Limit = &limit
		} else if *call.Limit < 1 || *call.Limit > listSubscribersMaxLimit {
			return reject(http.StatusBadRequest, "invalid limit")
		}
		return nil
	}
	if !imsiPattern.MatchString(call.IMSI) {
		return reject(http.StatusBadRequest, "invalid IMSI")
	}
	switch call.Op {
	case "add":
		if call.Status != nil || call.ODB != nil || call.After != nil || call.Limit != nil {
			return reject(http.StatusBadRequest, "unexpected subscriber fields")
		}
		if !hex32Pattern.MatchString(call.K) || !hex32Pattern.MatchString(call.OPC) {
			return reject(http.StatusBadRequest, "invalid K or OPc")
		}
		if call.DNN == "" {
			call.DNN = "internet"
		}
		if call.SST == nil {
			sst := 1
			call.SST = &sst
		} else if *call.SST < 1 || *call.SST > 255 {
			return reject(http.StatusBadRequest, "invalid SST")
		}
		if call.SD != nil && !sdPattern.MatchString(*call.SD) {
			return reject(http.StatusBadRequest, "invalid SD")
		}
	case "set_status":
		if call.K != "" || call.OPC != "" || call.DNN != "" || call.SST != nil || call.SD != nil || call.After != nil || call.Limit != nil {
			return reject(http.StatusBadRequest, "unexpected subscriber fields")
		}
		if call.Status == nil || (*call.Status != 0 && *call.Status != 1) {
			return reject(http.StatusBadRequest, "invalid subscriber_status")
		}
		if call.ODB == nil {
			odb := 0
			call.ODB = &odb
		} else if *call.ODB < 0 || *call.ODB > 8 {
			return reject(http.StatusBadRequest, "invalid operator_determined_barring")
		}
	default:
		if call.K != "" || call.OPC != "" || call.DNN != "" || call.SST != nil || call.SD != nil || call.Status != nil || call.ODB != nil || call.After != nil || call.Limit != nil {
			return reject(http.StatusBadRequest, "unexpected subscriber fields")
		}
	}
	return nil
}

func (call subscriberCall) environ() []string {
	env := []string{envB64("OP", call.Op)}
	if call.Op != "list" {
		env = append(env, envB64("IMSI", call.IMSI))
	}
	switch call.Op {
	case "add":
		env = append(env,
			envB64("K", call.K),
			envB64("OPC", call.OPC),
			envB64("DNN", call.DNN),
			envB64("SST", strconv.Itoa(*call.SST)),
		)
		if call.SD != nil {
			env = append(env, envB64("SD", *call.SD))
		}
	case "set_status":
		env = append(env, envB64("STATUS", strconv.Itoa(*call.Status)), envB64("ODB", strconv.Itoa(*call.ODB)))
	case "list":
		env = append(env, envB64("LIMIT", strconv.Itoa(*call.Limit)))
		if call.After != nil {
			env = append(env, envB64("AFTER", *call.After))
		}
	}
	return env
}

func envB64(key, value string) string {
	return key + "=" + base64.StdEncoding.EncodeToString([]byte(value))
}

func mongoshArgs(containerID string, env []string) ([]string, error) {
	if !containerIDPattern.MatchString(containerID) {
		return nil, errors.New("unexpected MongoDB container id")
	}
	args := []string{"exec"}
	for _, item := range env {
		if !envArgPattern.MatchString(item) {
			return nil, errors.New("unexpected mongosh environment")
		}
		args = append(args, "-e", item)
	}
	return append(args, containerID, "mongosh", "open5gs", "--quiet", "--norc", "--eval", subscriberJS), nil
}

func (c probeConfig) mongodbID(ctx context.Context) (id string, err error) {
	_, end := step(ctx, "docker ps")
	defer func() { end(err) }()
	out, err := exec.CommandContext(ctx, "/usr/bin/docker", "ps",
		"--filter", "label=com.docker.compose.project="+c.project,
		"--filter", "label=com.docker.compose.service=mongodb",
		"--filter", "status=running",
		"--format", "{{.ID}}").CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			detail = err.Error()
		}
		err = errors.New(detail)
		return "", err
	}
	ids := strings.Fields(string(out))
	if len(ids) != 1 {
		err = errors.New("expected one running MongoDB container")
		return "", err
	}
	return ids[0], nil
}

func runMongosh(ctx context.Context, containerID string, env []string) ([]byte, error) {
	args, err := mongoshArgs(containerID, env)
	if err != nil {
		return nil, reject(http.StatusBadGateway, "Database error: "+err.Error())
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/docker", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err == nil {
		payload := lastJSON(stdout.Bytes())
		if !json.Valid(payload) {
			return nil, reject(http.StatusBadGateway, "Database error: invalid mongosh response")
		}
		return payload, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && (exitErr.ExitCode() == 2 || exitErr.ExitCode() == 3) {
		var payload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(lastJSON(stdout.Bytes()), &payload) == nil && payload.Error != "" {
			status := http.StatusNotFound
			if exitErr.ExitCode() == 3 {
				status = http.StatusConflict
			}
			return nil, reject(status, payload.Error)
		}
	}
	detail := strings.TrimSpace(stderr.String())
	if detail == "" {
		detail = strings.TrimSpace(stdout.String())
	}
	if detail == "" {
		detail = err.Error()
	}
	if len(detail) > 500 {
		detail = detail[:500]
	}
	return nil, reject(http.StatusBadGateway, "Database error: "+detail)
}

func lastJSON(out []byte) []byte {
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) > 0 && line[0] == '{' {
			return line
		}
	}
	return bytes.TrimSpace(out)
}

func (c probeConfig) applySubscriber(ctx context.Context, call subscriberCall) (map[string]any, error) {
	if err := validateSubscriber(&call); err != nil {
		return nil, err
	}
	id, err := c.mongodbID(ctx)
	if err != nil {
		return nil, reject(http.StatusBadGateway, "Database error: "+err.Error())
	}
	sctx, end := step(ctx, "mongosh "+call.Op)
	payload, err := runMongosh(sctx, id, call.environ())
	end(spanErr(err))
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(payload, &doc); err != nil {
		return nil, reject(http.StatusBadGateway, "Database error: invalid mongosh response")
	}
	return doc, nil
}

func (c probeConfig) subscriberHTTP(w http.ResponseWriter, r *http.Request) {
	mediaType, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if strings.TrimSpace(mediaType) != "application/json" {
		http.Error(w, "invalid subscriber request", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<10+1))
	if err != nil {
		http.Error(w, "invalid subscriber request", http.StatusBadRequest)
		return
	}
	if len(body) > 8<<10 {
		http.Error(w, "subscriber request is too large", http.StatusRequestEntityTooLarge)
		return
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var call subscriberCall
	if err := dec.Decode(&call); err != nil {
		http.Error(w, "invalid subscriber request", http.StatusBadRequest)
		return
	}
	var extra struct{}
	if err := dec.Decode(&extra); err != io.EOF {
		http.Error(w, "invalid subscriber request", http.StatusBadRequest)
		return
	}
	doc, err := c.applySubscriber(extractTrace(r.Context(), r.Header), call)
	if err != nil {
		status := http.StatusBadGateway
		var toolErr *subscriberError
		if errors.As(err, &toolErr) {
			status = toolErr.status
		}
		if status >= 500 {
			log.Print(err)
		}
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(doc); err != nil {
		log.Print(err)
	}
}

func noExtraProperties() *jsonschema.Schema {
	return &jsonschema.Schema{Not: &jsonschema.Schema{}}
}

func subscriberOutputSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", AdditionalProperties: &jsonschema.Schema{}}
}

func imsiProperty() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "string",
		Pattern:     `^[0-9]{6,15}$`,
		Description: "IMSI, digits only, for example 999700000000001",
	}
}

func objectSchema(required []string, props map[string]*jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:                 "object",
		Required:             required,
		Properties:           props,
		AdditionalProperties: noExtraProperties(),
	}
}

func closedWorld(readOnly, destructive, idempotent bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		ReadOnlyHint:    readOnly,
		DestructiveHint: boolPtr(destructive),
		IdempotentHint:  idempotent,
		OpenWorldHint:   boolPtr(false),
	}
}

func boolPtr(v bool) *bool { return &v }

type addSubscriberIn struct {
	IMSI string  `json:"imsi"`
	K    string  `json:"k"`
	OPC  string  `json:"opc"`
	DNN  string  `json:"dnn,omitempty"`
	SST  *int    `json:"sst,omitempty"`
	SD   *string `json:"sd,omitempty"`
}

type setSubscriberStatusIn struct {
	IMSI             string `json:"imsi"`
	SubscriberStatus int    `json:"subscriber_status"`
	ODB              *int   `json:"operator_determined_barring,omitempty"`
}

type imsiIn struct {
	IMSI string `json:"imsi"`
}

type subscriberSummary struct {
	IMSI     string   `json:"imsi"`
	Status   int      `json:"subscriber_status"`
	ODB      int      `json:"operator_determined_barring"`
	MSISDN   []string `json:"msisdn"`
	Sessions []string `json:"sessions"`
}

type listSubscribersIn struct {
	Limit *int    `json:"limit,omitempty"`
	After *string `json:"after,omitempty"`
}

type listSubscribersOut struct {
	Total       int                 `json:"total"`
	Subscribers []subscriberSummary `json:"subscribers"`
	Next        *string             `json:"next"`
}

func listSubscribersOutputSchema() *jsonschema.Schema {
	row := &jsonschema.Schema{
		Type: "object",
		Required: []string{
			"imsi", "subscriber_status", "operator_determined_barring", "msisdn", "sessions",
		},
		Properties: map[string]*jsonschema.Schema{
			"imsi":                        imsiProperty(),
			"subscriber_status":           {Type: "integer"},
			"operator_determined_barring": {Type: "integer"},
			"msisdn":                      {Type: "array", Items: &jsonschema.Schema{Type: "string"}},
			"sessions":                    {Type: "array", Items: &jsonschema.Schema{Type: "string"}},
		},
		AdditionalProperties: noExtraProperties(),
	}
	return &jsonschema.Schema{
		Type:     "object",
		Required: []string{"total", "subscribers", "next"},
		Properties: map[string]*jsonschema.Schema{
			"total":       {Type: "integer"},
			"subscribers": {Type: "array", Items: row},
			"next": {
				Description: "IMSI of the last subscriber in this page. Pass it as after to read the next page. Null on the last page.",
				AnyOf: []*jsonschema.Schema{
					imsiProperty(),
					{Type: "null"},
				},
			},
		},
		AdditionalProperties: noExtraProperties(),
	}
}

func listSubscribers(ctx context.Context, socket string, in listSubscribersIn) (listSubscribersOut, error) {
	doc, err := postSubscriber(ctx, socket, subscriberCall{Op: "list", Limit: in.Limit, After: in.After})
	if err != nil {
		return listSubscribersOut{}, err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return listSubscribersOut{}, errors.New("Database error: invalid subscriber response")
	}
	var out listSubscribersOut
	if err := json.Unmarshal(raw, &out); err != nil {
		return listSubscribersOut{}, errors.New("Database error: invalid subscriber response")
	}
	if out.Subscribers == nil {
		out.Subscribers = []subscriberSummary{}
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.Int("subscribers.total", out.Total),
		attribute.Int("subscribers.page", len(out.Subscribers)),
	)
	return out, nil
}

func registerSubscriberTools(server *mcp.Server, socket string) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "add_subscriber",
		Description: "Add a subscriber, with the same values as `open5gs-dbctl add` (`add_ue_with_slice` when sd is given).\n\n" +
			"Defaults: one slice with one IPv4v6 session, 1 Gbps AMBR, AMF field 8000. A UE that the core rejected " +
			"before the subscriber existed stops trying, so restart it after adding the subscriber.",
		Annotations: closedWorld(false, false, false),
		InputSchema: objectSchema([]string{"imsi", "k", "opc"}, map[string]*jsonschema.Schema{
			"imsi": imsiProperty(),
			"k":    {Type: "string", Pattern: `^[0-9A-Fa-f]{32}$`, Description: "Permanent key K, 32 hex digits"},
			"opc":  {Type: "string", Pattern: `^[0-9A-Fa-f]{32}$`, Description: "OPc, 32 hex digits"},
			"dnn": {
				Type: "string", MinLength: jsonschema.Ptr(1), Default: json.RawMessage(`"internet"`),
				Description: "Data network name (APN) of the subscribed session",
			},
			"sst": {
				Type: "integer", Minimum: jsonschema.Ptr(1.0), Maximum: jsonschema.Ptr(255.0),
				Default: json.RawMessage(`1`), Description: "Slice/service type of the subscribed slice",
			},
			"sd": {
				Description: "Slice differentiator, 6 hex digits",
				AnyOf: []*jsonschema.Schema{
					{Type: "string", Pattern: `^[0-9A-Fa-f]{6}$`},
					{Type: "null"},
				},
			},
		}),
		OutputSchema: subscriberOutputSchema(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in addSubscriberIn) (*mcp.CallToolResult, map[string]any, error) {
		call := subscriberCall{Op: "add", IMSI: in.IMSI, K: in.K, OPC: in.OPC, DNN: in.DNN, SST: in.SST, SD: in.SD}
		doc, err := postSubscriber(ctx, socket, call)
		return nil, doc, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "list_subscribers",
		Description: "List subscribers in IMSI order, one page at a time. Each entry has its IMSI, subscriber status, " +
			"operator-determined barring, MSISDNs and session names. Keys are omitted; use get_subscriber for one full record.\n\n" +
			"limit defaults to 100 and cannot exceed 100. The reply's next is the cursor: pass it as after to read the following page. " +
			"next is null on the last page. total is the size of the whole collection.",
		Annotations: closedWorld(true, false, false),
		InputSchema: objectSchema(nil, map[string]*jsonschema.Schema{
			"limit": {
				Type: "integer", Minimum: jsonschema.Ptr(1.0), Maximum: jsonschema.Ptr(100.0),
				Default: json.RawMessage(`100`), Description: "Page size, from 1 to 100",
			},
			"after": {
				Description: "Return subscribers whose IMSI is greater than this cursor. Omit it for the first page.",
				AnyOf: []*jsonschema.Schema{
					imsiProperty(),
					{Type: "null"},
				},
			},
		}),
		OutputSchema: listSubscribersOutputSchema(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listSubscribersIn) (*mcp.CallToolResult, listSubscribersOut, error) {
		out, err := listSubscribers(ctx, socket, in)
		return nil, out, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:         "get_subscriber",
		Description:  "Show a subscriber's record as stored in the database: keys, slices, sessions, bitrates and status.",
		Annotations:  closedWorld(true, false, false),
		InputSchema:  objectSchema([]string{"imsi"}, map[string]*jsonschema.Schema{"imsi": imsiProperty()}),
		OutputSchema: subscriberOutputSchema(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in imsiIn) (*mcp.CallToolResult, map[string]any, error) {
		doc, err := postSubscriber(ctx, socket, subscriberCall{Op: "get", IMSI: in.IMSI})
		return nil, doc, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "set_subscriber_status",
		Description: "Change a subscriber's Subscriber-Status and Operator-Determined-Barring (TS 29.272 7.3.29 and 7.3.30).\n\n" +
			"Does the same as `open5gs-dbctl subscriber_status`. Only Open5GS's 4G HSS uses these values: the 5G core " +
			"ignores them, so in this 5G standalone lab a barred subscriber can still register and get a PDU session.",
		Annotations: closedWorld(false, false, true),
		InputSchema: objectSchema([]string{"imsi", "subscriber_status"}, map[string]*jsonschema.Schema{
			"imsi": imsiProperty(),
			"subscriber_status": {
				Type: "integer", Minimum: jsonschema.Ptr(0.0), Maximum: jsonschema.Ptr(1.0),
				Description: "Subscriber-Status: 0 = SERVICE_GRANTED, 1 = OPERATOR_DETERMINED_BARRING",
			},
			"operator_determined_barring": {
				Type: "integer", Minimum: jsonschema.Ptr(0.0), Maximum: jsonschema.Ptr(8.0),
				Default: json.RawMessage(`0`), Description: odbDescription,
			},
		}),
		OutputSchema: subscriberOutputSchema(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in setSubscriberStatusIn) (*mcp.CallToolResult, map[string]any, error) {
		status := in.SubscriberStatus
		odb := 0
		if in.ODB != nil {
			odb = *in.ODB
		}
		doc, err := postSubscriber(ctx, socket, subscriberCall{
			Op: "set_status", IMSI: in.IMSI, Status: &status, ODB: &odb,
		})
		return nil, doc, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:         "delete_subscriber",
		Description:  "Delete a subscriber. A registered UE keeps its sessions, but its next registration is rejected.",
		Annotations:  closedWorld(false, true, false),
		InputSchema:  objectSchema([]string{"imsi"}, map[string]*jsonschema.Schema{"imsi": imsiProperty()}),
		OutputSchema: subscriberOutputSchema(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in imsiIn) (*mcp.CallToolResult, map[string]any, error) {
		doc, err := postSubscriber(ctx, socket, subscriberCall{Op: "delete", IMSI: in.IMSI})
		return nil, doc, err
	})
}

func postSubscriber(ctx context.Context, socket string, call subscriberCall) (doc map[string]any, err error) {
	if err = validateSubscriber(&call); err != nil {
		return nil, err
	}
	attrs := []attribute.KeyValue{attribute.String("subscriber.op", call.Op)}
	if call.Status != nil {
		attrs = append(attrs, attribute.Int("subscriber.status", *call.Status))
	}
	if call.ODB != nil {
		attrs = append(attrs, attribute.Int("subscriber.odb", *call.ODB))
	}
	trace.SpanFromContext(ctx).SetAttributes(attrs...)

	body, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}
	ctx, end := step(ctx, "host probe")
	defer func() { end(spanErr(err)) }()
	status, payload, err := callProbe(ctx, socket, http.MethodPost, "/v1/subscribers", body, 28*time.Second)
	if err != nil {
		err = fmt.Errorf("Database error: %w", err)
		return nil, err
	}
	if status != http.StatusOK {
		msg := strings.TrimSpace(string(payload))
		if msg == "" {
			msg = fmt.Sprintf("Database error: HTTP %d", status)
		}
		err = errors.New(msg)
		return nil, err
	}
	if err = json.Unmarshal(payload, &doc); err != nil {
		err = errors.New("Database error: invalid subscriber response")
		return nil, err
	}
	return doc, nil
}

// spanErr — текст для спана. Сообщения «нет абонента» и «уже есть» содержат IMSI, его в трассу не пишем.
func spanErr(err error) error {
	if err == nil {
		return nil
	}
	var toolErr *subscriberError
	if errors.As(err, &toolErr) {
		switch toolErr.status {
		case http.StatusNotFound:
			return errors.New("subscriber not found")
		case http.StatusConflict:
			return errors.New("subscriber already exists")
		}
	}
	msg := err.Error()
	if strings.Contains(msg, "No subscriber with IMSI ") {
		return errors.New("subscriber not found")
	}
	if strings.Contains(msg, "already exists") {
		return errors.New("subscriber already exists")
	}
	return err
}
