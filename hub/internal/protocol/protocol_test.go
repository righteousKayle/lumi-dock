package protocol

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func fixturePath(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join("..", "..", "..", "protocol", "v1", "fixtures", name)
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(fixturePath(t, name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func TestCrossLanguageControlFixtures(t *testing.T) {
	t.Run("agent_hello", func(t *testing.T) {
		var env Envelope
		if err := json.Unmarshal(readFixture(t, "agent_hello.json"), &env); err != nil {
			t.Fatal(err)
		}
		if env.Type != TypeAgentHello || env.ProtocolMajor != 1 {
			t.Fatalf("unexpected envelope: %+v", env)
		}
		var hello AgentHello
		if err := json.Unmarshal(env.Payload, &hello); err != nil {
			t.Fatal(err)
		}
		if hello.DeviceID != "dev_win_game_01" || len(hello.Sources) != 2 || !hello.AllowUpload {
			t.Fatalf("unexpected hello: %+v", hello)
		}
	})

	t.Run("agent_hello_extra_fields_forward_compat", func(t *testing.T) {
		var env Envelope
		if err := json.Unmarshal(readFixture(t, "agent_hello_extra_fields.json"), &env); err != nil {
			t.Fatal(err)
		}
		var hello AgentHello
		if err := json.Unmarshal(env.Payload, &hello); err != nil {
			t.Fatal(err)
		}
		if hello.ActiveRecording.Ownership != "external_unknown" || len(hello.ActiveRecording.Tracks) != 1 {
			t.Fatalf("unexpected external ownership hello: %+v", hello)
		}
	})

	t.Run("hub_hello_ack_and_incompatible", func(t *testing.T) {
		var env Envelope
		if err := json.Unmarshal(readFixture(t, "hub_hello_ack.json"), &env); err != nil {
			t.Fatal(err)
		}
		var ack HubHelloAck
		if err := json.Unmarshal(env.Payload, &ack); err != nil {
			t.Fatal(err)
		}
		if !ack.Accepted || len(ack.Targets) != 2 || ack.Targets[1].Available {
			t.Fatalf("unexpected ack: %+v", ack)
		}

		var env2 Envelope
		if err := json.Unmarshal(readFixture(t, "hub_hello_ack_incompatible.json"), &env2); err != nil {
			t.Fatal(err)
		}
		var ack2 HubHelloAck
		if err := json.Unmarshal(env2.Payload, &ack2); err != nil {
			t.Fatal(err)
		}
		if ack2.Accepted || ack2.UpgradeHint == nil {
			t.Fatalf("expected upgrade hint: %+v", ack2)
		}
	})

	t.Run("commands_and_partial_failure", func(t *testing.T) {
		for _, fn := range []string{"hub_command_start.json", "hub_command_stop.json"} {
			var env Envelope
			if err := json.Unmarshal(readFixture(t, fn), &env); err != nil {
				t.Fatalf("%s: %v", fn, err)
			}
			var cmd HubCommand
			if err := json.Unmarshal(env.Payload, &cmd); err != nil {
				t.Fatalf("%s payload: %v", fn, err)
			}
			if cmd.SessionID == "" || cmd.CommandID == "" {
				t.Fatalf("%s missing ids", fn)
			}
		}
		var env Envelope
		if err := json.Unmarshal(readFixture(t, "agent_command_ack_partial_failure.json"), &env); err != nil {
			t.Fatal(err)
		}
		var ack AgentCommandAck
		if err := json.Unmarshal(env.Payload, &ack); err != nil {
			t.Fatal(err)
		}
		if len(ack.TrackResults) != 2 || ack.TrackResults[0].Status != "recording" || ack.TrackResults[1].Status != "failed" {
			t.Fatalf("unexpected partial failure ack: %+v", ack)
		}
	})

	t.Run("segments_anomalies_clock", func(t *testing.T) {
		var env Envelope
		if err := json.Unmarshal(readFixture(t, "agent_segment_ready.json"), &env); err != nil {
			t.Fatal(err)
		}
		var sr AgentSegmentReady
		if err := json.Unmarshal(env.Payload, &sr); err != nil {
			t.Fatal(err)
		}
		if sr.SegmentID != "seg_01" || sr.SizeBytes != 1048576 {
			t.Fatalf("unexpected segment ready: %+v", sr)
		}

		if err := json.Unmarshal(readFixture(t, "agent_segment_final_list.json"), &env); err != nil {
			t.Fatal(err)
		}
		var fl AgentSegmentFinalList
		if err := json.Unmarshal(env.Payload, &fl); err != nil {
			t.Fatal(err)
		}
		if len(fl.Segments) != 2 || fl.TerminalStatus != "ended" {
			t.Fatalf("unexpected final list: %+v", fl)
		}

		if err := json.Unmarshal(readFixture(t, "agent_anomaly_drift.json"), &env); err != nil {
			t.Fatal(err)
		}
		var an AgentAnomaly
		if err := json.Unmarshal(env.Payload, &an); err != nil {
			t.Fatal(err)
		}
		if an.Code != "source_drift" || an.Severity != "critical" {
			t.Fatalf("unexpected anomaly: %+v", an)
		}

		if err := json.Unmarshal(readFixture(t, "hub_clock_ping.json"), &env); err != nil {
			t.Fatal(err)
		}
		var ping HubClockPing
		if err := json.Unmarshal(env.Payload, &ping); err != nil {
			t.Fatal(err)
		}
		if ping.PingID != "clk_001" {
			t.Fatalf("unexpected ping: %+v", ping)
		}

		if err := json.Unmarshal(readFixture(t, "agent_clock_pong.json"), &env); err != nil {
			t.Fatal(err)
		}
		var pong AgentClockPong
		if err := json.Unmarshal(env.Payload, &pong); err != nil {
			t.Fatal(err)
		}
		if pong.AgentRecvMonoMs != 900007 {
			t.Fatalf("unexpected pong: %+v", pong)
		}
	})

	t.Run("manifests", func(t *testing.T) {
		var sm SessionManifest
		if err := json.Unmarshal(readFixture(t, "session_manifest.json"), &sm); err != nil {
			t.Fatal(err)
		}
		if sm.SchemaVersion != "1.0" || sm.Summary.ArchivedTracks != 1 || len(sm.Tracks) != 1 {
			t.Fatalf("unexpected session manifest: %+v", sm)
		}

		var mm MarkersManifest
		if err := json.Unmarshal(readFixture(t, "markers_manifest.json"), &mm); err != nil {
			t.Fatal(err)
		}
		if len(mm.Markers) != 2 || mm.Markers[1].Source != "external" {
			t.Fatalf("unexpected markers manifest: %+v", mm)
		}
	})
}

func TestPreviewFrameRoundTrip(t *testing.T) {
	hdr := PreviewFrameHeader{
		SourceID:      "src_display_1",
		CapturedAtUTC: NowUTC(),
		MonotonicMs:   4242,
		Width:         320,
		Height:        180,
		Seq:           7,
		MimeType:      "image/jpeg",
	}
	payload := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 0xFF, 0xD9}
	encoded, err := EncodePreviewFrame(hdr, payload)
	if err != nil {
		t.Fatal(err)
	}
	decHdr, decImg, err := DecodePreviewFrame(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if decHdr != hdr || len(decImg) != len(payload) {
		t.Fatalf("mismatch after decode: %+v vs %+v", decHdr, hdr)
	}
}
