package dispatch

import (
	"strings"
	"testing"
)

func TestSummarizeUpstreamErrorBody(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "openai error.message",
			body: `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota"}}`,
			want: "You exceeded your current quota",
		},
		{
			name: "codebuddy message",
			body: `{"code":11128,"message":"您使用 Hy4.1 flash 模型的免费额度已超出频率限制"}`,
			want: "您使用 Hy4.1 flash 模型的免费额度已超出频率限制",
		},
		{
			name: "nested data.msg",
			body: `{"data":{"msg":"rate limit exceeded"}}`,
			want: "rate limit exceeded",
		},
		{
			name: "plain text",
			body: "  too   many\n requests  ",
			want: "too many requests",
		},
		{
			name: "empty",
			body: "   ",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SummarizeUpstreamErrorBody(tc.body); got != tc.want {
				t.Fatalf("SummarizeUpstreamErrorBody(%q) = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
}

func TestSummarizeUpstreamErrorBodyTruncatesUTF8Safely(t *testing.T) {
	got := SummarizeUpstreamErrorBody(strings.Repeat("限", maxUpstreamErrorSummaryBytes))
	if len(got) > maxUpstreamErrorSummaryBytes+len("…") {
		t.Fatalf("summary too long: %d bytes", len(got))
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("expected ellipsis suffix, got %q", got)
	}
	for _, r := range got {
		if r == '\uFFFD' {
			t.Fatalf("truncation split a UTF-8 rune: %q", got)
		}
	}
}
