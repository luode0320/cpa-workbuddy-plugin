package usagestats

import (
	"strings"
	"testing"
)

func TestPublicDashboardRefreshButtonIntact(t *testing.T) {
	page := string(DashboardHTML())
	if !strings.Contains(page, `id="refreshButton"`) {
		t.Fatal("public dashboard lost the refresh button tag head")
	}
	if !strings.Contains(page, `id="refreshButton" class="control primary"`) {
		t.Fatal("refresh button lost its attributes (bare attribute blob regression)")
	}
	if strings.Count(page, `class="control primary" type="button" title="Refresh now"`) != 1 {
		t.Fatal("unexpected refresh button attribute count")
	}
	// Export controls must stay stripped in the public dashboard.
	if strings.Contains(page, `id="exportButton"`) {
		t.Fatal("public dashboard still renders export button")
	}
	if strings.Contains(page, `id="exportMenu"`) {
		t.Fatal("public dashboard still renders export menu")
	}
	// Reset stays stripped too.
	if strings.Contains(page, `id="resetButton"`) {
		t.Fatal("public dashboard still renders reset button")
	}
	// Full dashboard keeps everything.
	full := fullDashboardHTML
	if !strings.Contains(full, `id="exportButton"`) {
		t.Fatal("full dashboard lost export button")
	}
	if !strings.Contains(full, `id="refreshButton"`) {
		t.Fatal("full dashboard lost refresh button")
	}
}



