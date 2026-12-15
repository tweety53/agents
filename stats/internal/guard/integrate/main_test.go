//go:build !integration

package integrate

import (
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestMain(m *testing.M) { guardtest.Main(m) }
