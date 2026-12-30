package provider

import (
	"strings"
	"testing"
)

func TestRound3ChineseEmailLocalRedaction(t *testing.T) {
	for _, in := range []string{"用户@example.com 失败", "开发@xn--fiqs8s 报错", "用户@[ 192.168.1.1 ]"} {
		out := RedactSensitiveErrorText(in)
		if out == in || !strings.Contains(out, "[redacted-email]") {
			t.Fatalf("not redacted %q -> %q", in, out)
		}
	}
}
