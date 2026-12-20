package server

import (
	"strings"
	"testing"
)

// 流式 SSE 里 usage 出现在最后一个 chunk；chunk 可能在任意字节处被切开，
// scanUsageLines 必须把跨读的半行拼回并抽出 usage 的 JSON。
func TestScanUsageLinesExtractsUsageAcrossChunks(t *testing.T) {
	full := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":333,\"completion_tokens\":28,\"total_tokens\":361}}\n\n" +
		"data: [DONE]\n\n"

	var lineBuf, usageBuf []byte
	// 故意在任意位置切成小块喂进去
	for i := 0; i < len(full); i += 7 {
		end := i + 7
		if end > len(full) {
			end = len(full)
		}
		lineBuf, usageBuf = scanUsageLines(lineBuf, []byte(full[i:end]), usageBuf)
	}
	got := string(usageBuf)
	for _, want := range []string{`"prompt_tokens":333`, `"completion_tokens":28`, `"total_tokens":361`} {
		if !strings.Contains(got, want) {
			t.Fatalf("usageBuf 缺 %s，got %q", want, got)
		}
	}
	if strings.HasPrefix(got, "data:") {
		t.Fatalf("usageBuf 不应带 data: 前缀，got %q", got)
	}
}

// 没有 usage 的流不应产生 usageBuf。
func TestScanUsageLinesNoUsage(t *testing.T) {
	var lineBuf, usageBuf []byte
	lineBuf, usageBuf = scanUsageLines(nil, []byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\ndata: [DONE]\n\n"), nil)
	if usageBuf != nil {
		t.Fatalf("不应有 usage，got %q", string(usageBuf))
	}
	if len(lineBuf) != 0 {
		t.Fatalf("行缓冲应已清空，got %q", string(lineBuf))
	}
}
