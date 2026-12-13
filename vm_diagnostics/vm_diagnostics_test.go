package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestVMMetrics(t *testing.T) {
	cpu, err := parseVMCPUSample("cpu 100 0 0 200 10 0 0 5 10 0\n",
		"cpu 130 0 0 250 20 0 0 15 50 0\ncpu0 60\ncpu1 70\nintr 12", 500*time.Millisecond)
	if err != nil || cpu.LogicalCPUs != 2 || cpu.UtilizationPct != 30 || cpu.IOWaitPct != 10 || cpu.StealPct != 10 {
		t.Fatalf("incorrect CPU measurement: %+v, %v", cpu, err)
	}
	memory, err := parseVMMemory("MemTotal: 1024 kB\nMemFree: 64 kB\nMemAvailable: 256 kB\nSwapTotal: 512 kB\nSwapFree: 128 kB")
	if err != nil || memory.UsedBytes != 768*1024 || memory.SwapUsedBytes != 384*1024 {
		t.Fatalf("incorrect memory measurement: %+v, %v", memory, err)
	}
	if _, err := parseVMMemory("MemTotal: 1024 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB"); err == nil {
		t.Fatal("missing MemAvailable interpreted as zero bytes")
	}
	disks, err := parseVMDisks("Type 1B-blocks Used Avail Use% Mounted on\next4 1000 800 200 80% /\nxfs 2000 2001 -1 101% /srv/lab data\n")
	if err != nil || len(disks) != 2 || disks[1].Mount != "/srv/lab data" || disks[1].AvailableBytes != -1 {
		t.Fatalf("incorrect df output: %+v, %v", disks, err)
	}
}

func TestVMUpdateList(t *testing.T) {
	line := "fail2ban/stable-security 1.0.2-3 all [upgradable from: 1.0.2-2]\n"
	count, sample, err := parseVMUpdateList("Listing...\n" + strings.Repeat(line, 30))
	if err != nil || count != 30 || len(sample) != 25 || sample[0] != (vmPackage{"fail2ban:all", "1.0.2-3"}) {
		t.Fatalf("incorrect update counts: count %d, sample %+v, err %v", count, sample, err)
	}
	if count, _, err := parseVMUpdateList("Listing...\n"); err != nil || count != 0 {
		t.Fatalf("incorrect empty update list: count %d, err %v", count, err)
	}
}

func TestVMJournalReturnsCountsWithoutMessages(t *testing.T) {
	report := summarizeVMJournal(`{"PRIORITY":"4","MESSAGE":"Failed password for demo from 192.0.2.5"}
{"PRIORITY":"3","MESSAGE":"oom-kill: example"}
{"PRIORITY":"6","MESSAGE":"[sshd] Ban 192.0.2.5"}
{"PRIORITY":"5","MESSAGE":null}`, false)
	if report.Entries != 4 || report.Warnings != 1 || report.Errors != 1 || report.UnreadMessages != 1 ||
		report.Signals["ssh_auth_failure"] != 1 || report.Signals["out_of_memory"] != 1 || report.Signals["fail2ban_ban"] != 1 {
		t.Fatalf("incorrect journal summary: %+v", report)
	}
	data, err := json.Marshal(report)
	if err != nil || strings.Contains(string(data), "192.0.2.5") || strings.Contains(string(data), "demo") {
		t.Fatalf("unexpected journal output: %s (%v)", data, err)
	}
}

func TestVMJournalTimesAndSystemdEvents(t *testing.T) {
	report := summarizeVMJournal(`{"PRIORITY":"6","_PID":"1","__REALTIME_TIMESTAMP":"1797000002000000","MESSAGE":"demo.service: Scheduled restart job, restart counter is at 2."}
{"PRIORITY":"6","_PID":"1","__REALTIME_TIMESTAMP":"1797000001000000","MESSAGE":"demo.service: Scheduled restart job, restart counter is at 1."}
{"PRIORITY":"6","_PID":"1","__REALTIME_TIMESTAMP":"1797000003000000","MESSAGE":"Started Demo Service."}
{"PRIORITY":"6","_PID":"210","MESSAGE":"Stopped unrelated worker"}
{"PRIORITY":"4","__REALTIME_TIMESTAMP":"1797000004000000","MESSAGE":"unknown warning"}`, false)
	restarts := report.SignalTimes["service_restart_scheduled"]
	if report.Signals["service_restart_scheduled"] != 2 || report.Signals["service_started"] != 1 ||
		report.Signals["service_stopped"] != 0 || report.Signals["unclassified_warning"] != 1 ||
		!restarts.FirstSeen.Equal(time.Unix(1797000001, 0)) || !restarts.LastSeen.Equal(time.Unix(1797000002, 0)) {
		t.Fatalf("incorrect lifecycle summary: %+v", report)
	}
}

func TestVMJournalExcerptsGroupSanitizedWarnings(t *testing.T) {
	report := summarizeVMJournal(`{"PRIORITY":"4","__REALTIME_TIMESTAMP":"1797000002000000","MESSAGE":"Failed password for demo from 192.0.2.5 token=first-secret"}
{"PRIORITY":"4","__REALTIME_TIMESTAMP":"1797000001000000","MESSAGE":"Failed password for other from 2001:db8::1 token=second-secret"}
{"PRIORITY":"3","__REALTIME_TIMESTAMP":"1797000003000000","MESSAGE":"connection closed\nAuthorization: Bearer confidential-bearer"}
{"PRIORITY":"6","MESSAGE":"informational record"}`, true)
	if report.Warnings != 2 || report.Errors != 1 || len(report.MessageGroups) != 2 {
		t.Fatalf("incorrect excerpts: %+v", report)
	}
	warning := report.MessageGroups[1]
	if warning.Message != "Failed password for [user] from [address] token=[redacted]" || warning.Count != 2 ||
		!warning.FirstSeen.Equal(time.Unix(1797000001, 0)) || !warning.LastSeen.Equal(time.Unix(1797000002, 0)) {
		t.Fatalf("incorrect warning group: %+v", warning)
	}
	if got := report.MessageGroups[0].Message; got != "connection closed Authorization=[redacted]" {
		t.Fatalf("unexpected error excerpt: %q", got)
	}
}

func TestVMJournalExcerptsAreBounded(t *testing.T) {
	groups := make(vmLogGroups)
	for i := 0; i < vmJournalMessageLimit+2; i++ {
		groups.add(4, string(rune('a'+i)), time.Time{})
	}
	groups.add(3, strings.Repeat("я", vmJournalMessageLength+5), time.Time{})
	kept, omitted := groups.summary()
	if len(kept) != vmJournalMessageLimit || omitted != 3 || len([]rune(kept[0].Message)) != vmJournalMessageLength+1 || kept[0].Priority != 3 {
		t.Fatalf("unexpected message limits: kept=%d omitted=%d first=%+v", len(kept), omitted, kept[0])
	}
}

func TestVMFail2banFileRespectsTimeWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fail2ban.log")
	data := `2026-12-08 16:00:00,000 fail2ban.actions [512]: NOTICE [sshd] Ban 192.0.2.1
2026-12-10 15:00:00,000 fail2ban.actions [512]: NOTICE [sshd] Unban 192.0.2.1
2026-12-10 15:00:01,000 fail2ban.actions [512]: ERROR action failed
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 12, 9, 16, 0, 0, 0, time.Local)
	report := readVMFail2banFile(path, since)
	if report.Entries != 2 || report.Errors != 1 || report.Signals["fail2ban_unban"] != 1 || report.Signals["fail2ban_ban"] != 0 {
		t.Fatalf("incorrect file summary: %+v", report)
	}
	if seen := report.SignalTimes["fail2ban_unban"].FirstSeen; !seen.Equal(time.Date(2026, 12, 10, 15, 0, 0, 0, time.Local)) {
		t.Fatalf("incorrect fail2ban event time: %v", seen)
	}
	if len(report.MessageGroups) != 1 || report.MessageGroups[0].Message != "action failed" {
		t.Fatalf("incorrect fail2ban error excerpt: %+v", report.MessageGroups)
	}
}

func TestVMSystemdDeduplicatesSSHAlias(t *testing.T) {
	units := parseVMUnits(`Id=ssh.service
LoadState=loaded
ActiveState=active
NRestarts=0

Id=ssh.service
LoadState=loaded
ActiveState=active
NRestarts=0

Id=fail2ban.service
LoadState=loaded
ActiveState=failed
Result=exit-code
NRestarts=2`)
	if len(units) != 2 || units[0].Name != "ssh.service" || units[1].ActiveState != "failed" ||
		units[1].Restarts == nil || *units[1].Restarts != 2 {
		t.Fatalf("incorrect unit report: %+v", units)
	}
}

func TestVMDiagnosticsDirectMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	t.Setenv("MCP_VM_DIAGNOSTICS_ONLY", "")
	server := newMCPServerWithVMDiagnostics("v1", "", nil)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if !strings.Contains(session.InitializeResult().Instructions, "сделай полный анализ виртуалки") {
		t.Fatal("MCP instructions missing the Russian request for VM diagnostics")
	}
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	foundVM, foundStatus := false, false
	for _, tool := range list.Tools {
		if tool.Name == "vm_diagnostics" {
			foundVM = true
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Fatal("expected read-only VM diagnostics")
			}
		}
		if tool.Name == "open5gs_status" {
			foundStatus = true
		}
	}
	if !foundVM || !foundStatus {
		t.Fatal("expected both VM diagnostics and the existing Open5GS status tool")
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "vm_diagnostics", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "linux" {
		if !result.IsError || len(result.Content) != 1 {
			t.Fatalf("expected Linux-only error, got %+v", result)
		}
		message, ok := result.Content[0].(*mcp.TextContent)
		if !ok || !strings.Contains(message.Text, "Linux") {
			t.Fatalf("unexpected error content: %+v", result.Content)
		}
		return
	}
	if result.IsError {
		t.Fatalf("direct VM diagnostics failed: %+v", result.Content)
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var report vmDiagnostics
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	hostname, err := os.Hostname()
	if err != nil || report.CollectedAt.IsZero() || report.Host.Hostname != hostname || report.CPU == nil || report.Memory == nil {
		t.Fatalf("expected a report from the local Linux host: %+v", report)
	}
}
