package billing

import (
	"os"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

// 允许该包既有 httptest 用 loopback/http 地址测试上游端点；仅测试二进制生效。
func TestMain(m *testing.M) {
	provider.SetAllowInsecureTestEndpointsForTests(true)
	os.Exit(m.Run())
}
