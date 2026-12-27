//go:build integration && linux

package systemd_test

import (
	"context"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

func assertFailedServiceRecovery(t *testing.T, ctx context.Context, bus *dbus.Conn, binary, baseUnit string) {
	t.Helper()
	base, _ := strings.CutSuffix(baseUnit, ".service")
	unit, other := base+"-recovery.service", base+"-unrelated.service"
	marker := base + "-before-reader"
	ready := filepath.Join(t.TempDir(), "allow-recovery")
	refs := make(map[string]bool, 2)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		for name := range refs {
			err := bus.Object(managerDestination, managerPath).
				CallWithContext(cleanup, managerInterface+".ResetFailedUnit", 0, name).Err
			if err != nil && !noSuchUnit(err) {
				t.Errorf("reset disposable failed unit %s: %v", name, err)
			}
		}
		cleanupUnits(t, bus, []string{unit, other}, refs)
	})
	startFailureFixture(t, ctx, bus, unit, ready, marker, refs)
	startFailureFixture(t, ctx, bus, other, ready, "unrelated-"+marker, refs)
	if err := exec.CommandContext(ctx, "/usr/bin/journalctl", "--sync").Run(); err != nil {
		t.Fatalf("persist native service stderr before broker startup: %v", err)
	}

	restart := v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART
	broker, err := client.Local(ctx, binary, &client.LocalOptions{
		AllowLogs: true, ServiceGrants: []servicecontrol.Grant{{
			Manager: "systemd", Scope: "system", AllSystemServices: true, Actions: []v1.ServiceControlAction{restart},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })

	batch, err := broker.Call(ctx, &v1.Request{Probe: "service-units", Operation: v1.Operation_GET, Id: unit})
	if err != nil || len(batch.GetRecords()) != 1 {
		t.Fatalf("inspect selected failed unit: %v, %v", batch, err)
	}
	selected := batch.GetRecords()[0].GetServiceUnit()
	details := selected.GetDetails()
	if selected.GetName() != unit || selected.GetActiveState() != "failed" || details.GetResult() != "exit-code" ||
		details.GetExecMainCode() != 1 || details.GetExecMainStatus() != 23 || details.GetExecMainExitRealtimeUs() == 0 ||
		details.GetStateChangeRealtimeUs() == 0 || details.GetMainPid() != 0 || details.GetMainProcessRowId() != "" {
		t.Fatalf("failed unit inspection did not retain native exit evidence: %v", selected)
	}
	failure := time.UnixMicro(int64(details.GetStateChangeRealtimeUs()))
	query := &v1.LogHistoryRequest{
		SystemdUnit: unit, StartUnixNano: failure.Add(-3 * time.Second).UnixNano(),
		EndUnixNano: failure.Add(3 * time.Second).UnixNano(),
	}
	history, err := broker.LogHistory(ctx, query)
	if err != nil || history.GetSource().GetNativeName() != unit ||
		history.GetSource().GetKind() != v1.LogSourceKind_LOG_SOURCE_KIND_SYSTEMD_UNIT || history.GetTruncated() {
		t.Fatalf("read exact unit history: %v, %v", history, err)
	}
	seen := false
	for _, row := range history.GetEntries() {
		if row.GetUnit() != unit || row.GetTimestampUnixNano() < query.GetStartUnixNano() ||
			row.GetTimestampUnixNano() > query.GetEndUnixNano() || strings.HasPrefix(row.GetMessage(), "unrelated-") {
			t.Fatalf("history escaped exact native unit or window: %v", row)
		}
		seen = seen || row.GetMessage() == marker
	}
	if !seen {
		t.Fatalf("missing service error emitted before broker startup: %v", history)
	}
	query.MaxEntries = 1
	limited, err := broker.LogHistory(ctx, query)
	if err != nil || !limited.GetTruncated() || len(limited.GetEntries()) != 1 ||
		limited.GetEntries()[0].GetMessage() != marker+"-last" {
		t.Fatalf("history omitted row bound or did not retain the newest native entry: %v, %v", limited, err)
	}

	follow, err := broker.LogSubscribe(ctx, &v1.LogSubscribeRequest{
		SourceId: history.GetSource().GetId(), StartMode: v1.LogStartMode_LOG_START_MODE_LIVE, LeaseMs: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := follow.Recv(ctx)
	_ = follow.Close()
	if err != nil || !started.GetStarted() || started.GetSourceId() != history.GetSource().GetId() ||
		started.GetInitialTailEntries() != 0 {
		t.Fatalf("history follow did not open a separate live reader: %v, %v", started, err)
	}

	inspection, err := broker.ServiceInspect(
		ctx,
		&v1.ServiceControlInspectRequest{Manager: "systemd", Scope: "system", Unit: unit},
	)
	if err != nil || inspection.GetExecMainStatus() != 23 || inspection.GetStateChangeRealtimeUs() == 0 ||
		len(inspection.GetAllowedActions()) != 1 || inspection.GetAllowedActions()[0] != restart {
		t.Fatalf("fresh exact restart inspection lost exit evidence or grant: %v, %v", inspection, err)
	}
	execute := func(ref *v1.ServiceControlRef) *v1.ServiceControlExecuteResult {
		t.Helper()
		observed, err := broker.ServiceExecute(ctx, &v1.ServiceControlExecuteRequest{Target: ref, Action: restart})
		if err != nil || observed.GetSubmission() != v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED {
			t.Fatalf("submit exact service restart: %v, %v", observed, err)
		}
		return observed
	}
	failed := execute(inspection.GetReference())
	if failed.GetRecovery() != v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_FAILED_AGAIN ||
		failed.GetAfter().GetActiveState() != "failed" || failed.GetAfter().GetExecMainStatus() != 23 ||
		failed.GetAfter().GetExecMainExitRealtimeUs() <= inspection.GetExecMainExitRealtimeUs() {
		t.Fatalf("accepted restart did not distinguish a new observed failure: %v", failed)
	}
	if err := os.WriteFile(ready, nil, 0600); err != nil {
		t.Fatal(err)
	}
	observed := execute(failed.GetAfter().GetReference())
	after := observed.GetAfter()
	native := awaitNative(t, ctx, bus, unit, "active")
	var path dbus.ObjectPath
	if err := bus.Object(managerDestination, managerPath).
		CallWithContext(ctx, managerInterface+".GetUnit", dbus.FlagNoAutoStart, unit).Store(&path); err != nil {
		t.Fatal(err)
	}
	value, err := readProperty(ctx, bus, path, "org.freedesktop.systemd1.Unit", "InvocationID")
	invocation, _ := value.([]byte)
	if err != nil || observed.GetRecovery() != v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_RUNNING ||
		after.GetActiveState() != "active" || after.GetSubState() != "running" || after.GetActiveEnterRealtimeUs() == 0 ||
		after.GetMainPid() == 0 || after.GetMainPid() != native.MainPID || after.GetMainProcessRowId() == "" ||
		after.GetInvocationId() == "" || after.GetInvocationId() != hex.EncodeToString(invocation) ||
		after.GetInvocationId() == failed.GetAfter().GetInvocationId() {
		t.Fatalf("restart did not verify the replacement activation and process: %v", observed)
	}
	process, err := broker.Call(
		ctx,
		&v1.Request{Probe: "processes", Operation: v1.Operation_GET, Id: after.GetMainProcessRowId()},
	)
	if err != nil || len(process.GetRecords()) != 1 ||
		process.GetRecords()[0].GetProcess().GetRef().GetPid() != native.MainPID {
		t.Fatalf("replacement lifetime did not resolve in process inventory: %v, %v", process, err)
	}
}

func startFailureFixture(
	t *testing.T,
	ctx context.Context,
	bus *dbus.Conn,
	name, ready, marker string,
	refs map[string]bool,
) {
	t.Helper()
	const script = `if [ -e "$1" ]; then exec /bin/sleep 300; fi; printf '%s\n' "$2" "$2-last" >&2; exit 23`
	properties := []property{
		{Name: "Type", Value: dbus.MakeVariant("simple")},
		{Name: "StandardError", Value: dbus.MakeVariant("journal")},
		{Name: "ExecStart", Value: dbus.MakeVariant([]execCommand{{
			Path: "/bin/sh", Arguments: []string{"/bin/sh", "-c", script, "service-recovery-fixture", ready, marker},
		}})},
	}
	manager := bus.Object(managerDestination, managerPath)
	if err := manager.CallWithContext(
		ctx,
		managerInterface+".StartTransientUnit",
		0,
		name,
		"fail",
		properties,
		[]auxiliaryUnit{},
	).Err; err != nil {
		t.Fatalf("start disposable unit %s: %v", name, err)
	}
	if err := manager.CallWithContext(ctx, managerInterface+".RefUnit", 0, name).Err; err != nil {
		t.Fatalf("hold disposable unit %s: %v", name, err)
	}
	refs[name] = true
	awaitNative(t, ctx, bus, name, "failed")
}
