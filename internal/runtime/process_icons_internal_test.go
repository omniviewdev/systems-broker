package runtime

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processicon"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func iconRequest(keys ...string) *v1.Request {
	return &v1.Request{Probe: processicon.Probe, Operation: v1.Operation_OPERATION_PROCESS_ICONS,
		ProcessIcons: &v1.ProcessIconsRequest{Keys: keys}}
}

func TestProcessIconsRequireIndependentGrantAndBoundedRequests(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe(processesProbeID)
	engine := runtimeTestNew(
		t,
		&Options{AllowProcessControl: true, AllowProcessDetail: true, AllowProcessInventory: true},
		probe,
	)
	key := strings.Repeat("a", processicon.KeySize)
	fetch := iconRequest(key)
	watch := &v1.Request{Probe: processesProbeID, Operation: v1.Operation_WATCH, Fields: []string{processicon.Field}}
	emit := func(*v1.Batch) error { t.Error("invalid or ungranted read emitted data"); return nil }
	for _, q := range []*v1.Request{fetch, watch} {
		runtimeTestCode(t, engine.Handle(t.Context(), q, emit), v1.Code_POLICY_DENIED)
	}
	for _, change := range []func(*v1.Request){
		func(q *v1.Request) { q.Probe = processesProbeID },
		func(q *v1.Request) { q.Operation = v1.Operation_WATCH },
		func(q *v1.Request) { q.ProcessIcons.Keys = append(q.ProcessIcons.Keys, key) },
		func(q *v1.Request) { q.ProcessIcons.Keys = []string{"/private/arbitrary-file"} },
		func(q *v1.Request) { q.ProcessInventory = &v1.ProcessInventoryRequest{} },
		func(q *v1.Request) { q.Filter = &v1.Filter{Pid: 10} },
	} {
		bad := proto.CloneOf(fetch)
		change(bad)
		runtimeTestCode(t, engine.Handle(t.Context(), bad, emit), v1.Code_INVALID_ARGUMENT)
	}
	watch.SourceGeneration = "retained"
	runtimeTestCode(t, engine.Handle(t.Context(), watch, emit), v1.Code_INVALID_ARGUMENT)
	watch.Operation = v1.Operation_HISTORY
	runtimeTestCode(t, engine.Handle(t.Context(), watch, emit), v1.Code_INVALID_ARGUMENT)
	if probe.collections.Load() != 0 {
		t.Fatal("denied or invalid icon requests triggered native collection")
	}
}

func TestProcessIconDataCannotEnterTelemetry(t *testing.T) {
	t.Parallel()
	engine := runtimeTestNew(t, nil)
	g := &group{request: &v1.Request{Probe: processesProbeID}}
	payload := &v1.Batch{ProcessIcons: &v1.ProcessIconsResult{Icons: []*v1.ProcessIcon{{Png: []byte{1, 2}}}}}
	raw, err := proto.Marshal(payload.GetProcessIcons())
	if err != nil {
		t.Fatal(err)
	}
	opaque := &v1.Batch{}
	tag := protowire.AppendTag(nil, processicon.BatchField, protowire.BytesType)
	opaque.ProtoReflect().SetUnknown(protowire.AppendBytes(tag, raw))
	for _, batch := range []*v1.Batch{payload, opaque} {
		runtimeTestCode(t, engine.prepareSnapshot(g, batch, time.Now()).err, v1.Code_INTERNAL)
		runtimeTestCode(t, engine.publishEvent(t.Context(), g, batch), v1.Code_INTERNAL)
	}
}

func TestProcessIconsFitNegotiatedBudgetWithoutResolvingUnknownKeys(t *testing.T) {
	t.Parallel()
	engine := &Runtime{ctx: t.Context(), instance: "target", processIcons: processicon.NewStore()}
	scan := processicon.FromContext(processicon.WithScan(t.Context(), engine.processIcons, time.Now()))
	seed := func(pid uint32, executable string, red uint8) (string, []byte) {
		img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
		img.SetNRGBA(1, 1, color.NRGBA{R: red, G: 24, A: 255})
		var out bytes.Buffer
		if err := png.Encode(&out, img); err != nil {
			t.Fatal(err)
		}
		ref := &v1.ProcessRef{HostId: "target", BootId: "boot", Namespace: "host", Pid: pid, StartToken: 1}
		key := scan.Resolve(ref, 501, func() []int32 { return []int32{31, 32} },
			func() processicon.Image { return processicon.Image{UniqueID: uint64(pid)} },
			func(processicon.Image) string { return executable },
			func(string, []byte) ([]byte, bool) { return out.Bytes(), true },
			func(processicon.Image) bool { return true })
		return key, out.Bytes()
	}
	a, data := seed(31, "/observed/first", 31)
	b, _ := seed(32, "/observed/second", 32)
	missing := strings.Repeat("0", processicon.KeySize)
	request := iconRequest(a, missing, b)
	want := &v1.Batch{
		InstanceId:   engine.instance,
		ProcessIcons: &v1.ProcessIconsResult{Icons: []*v1.ProcessIcon{{Key: a, Png: data}}},
	}
	ctx := extension.WithResponseBudget(t.Context(), proto.Size(want))
	if err := engine.handleProcessIcons(ctx, request.GetProcessIcons(), func(got *v1.Batch) error {
		if !proto.Equal(got, want) {
			t.Fatal("response included an unobserved key or exceeded negotiated budget")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
