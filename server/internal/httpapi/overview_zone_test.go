package httpapi

import (
	"testing"
	"time"

	"github.com/the-agency-labs/axiom/server/internal/db"
	"github.com/the-agency-labs/axiom/server/internal/library"
)

func TestOverviewZoneFallsBackToTheServers(t *testing.T) {
	home, err := time.LoadLocation("America/Vancouver")
	if err != nil {
		t.Skip(err)
	}
	s := &Server{Library: &library.Service{Loc: home}}
	for zone, want := range map[string]string{"": "America/Vancouver", "UTC": "America/Vancouver", "Asia/Tokyo": "Asia/Tokyo"} {
		if got := s.overviewLoc(&db.User{Timezone: zone}).String(); got != want {
			t.Errorf("%q: %s, want %s", zone, got, want)
		}
	}
}
