package profile

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	SetAllowInsecureTestEndpointsForTests(true)
	os.Exit(m.Run())
}
