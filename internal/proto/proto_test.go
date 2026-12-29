package proto_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/futuretea/tea-hc/internal/proto"
)

func TestPTYFrameAndResizeRoundtrip(t *testing.T) {
	raw := proto.EncodePTYFrame(9, proto.PTYSubData, []byte("\x1b[31mhi\x1b[0m"))
	cid, sub, payload, err := proto.DecodePTYFrame(raw)
	if err != nil || cid != 9 || sub != proto.PTYSubData || !bytes.Equal(payload, []byte("\x1b[31mhi\x1b[0m")) {
		t.Fatalf("unexpected decode: cid=%d sub=%d payload=%q err=%v", cid, sub, payload, err)
	}

	r := proto.EncodePTYResize(120, 42)
	cols, rows, err := proto.DecodePTYResize(r)
	if err != nil || cols != 120 || rows != 42 {
		t.Fatalf("unexpected resize decode: %dx%d err=%v", cols, rows, err)
	}

	if _, _, _, err := proto.DecodePTYFrame([]byte{1, 2}); !errors.Is(err, proto.ErrInvalidPTYFrame) {
		t.Fatalf("expected ErrInvalidPTYFrame on short frame, got %v", err)
	}
	if _, _, _, err := proto.DecodePTYFrame([]byte{0, 0, 0, 1, 99}); !errors.Is(err, proto.ErrInvalidPTYFrame) {
		t.Fatalf("expected ErrInvalidPTYFrame on bad subtype, got %v", err)
	}
}
