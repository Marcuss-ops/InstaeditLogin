package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Marcuss-ops/InstaeditLogin/internal/deliveries"
	"github.com/Marcuss-ops/InstaeditLogin/internal/models"
)

func TestConvertCatalogEntriesIncludesOpaqueDestination(t *testing.T) {
	entries := convertCatalogEntries([]deliveries.CatalogTargetEntry{{
		ResolvedTargetEntry: deliveries.ResolvedTargetEntry{
			PlatformAccountID: 381,
			Platform:          models.PlatformYouTube,
			ChannelID:         "UCready",
			ChannelName:       "Ready",
			Status:            models.AccountStatusActive,
			Enabled:           true,
		},
		ExternalDestinationID: "extdst_ready",
	}})
	if len(entries) != 1 || entries[0].ExternalDestinationID != "extdst_ready" || entries[0].CanPost == nil || !*entries[0].CanPost {
		t.Fatalf("catalog entry = %#v", entries)
	}
	if entries[0].Capabilities == nil || !entries[0].Capabilities.UploadVideo {
		t.Fatalf("catalog capabilities = %#v", entries[0].Capabilities)
	}
}

func TestEnsureCatalogDestinationsCreatesOnlyPublishableYouTubeDestinations(t *testing.T) {
	store := &fakeExternalDestinationStore{ByIDMap: map[string]*models.ExternalDestination{
		"extdst_disabled": {
			ID: "extdst_disabled", SourceSystem: veloxIntegrationSourceSystem,
			WorkspaceID: 5, PlatformAccountID: 12, Enabled: false,
		},
	}}
	module := &VeloxModule{deps: VeloxModuleDeps{ExternalDestinationStore: store}}
	entries := []deliveries.CatalogTargetEntry{
		{ResolvedTargetEntry: deliveries.ResolvedTargetEntry{
			PlatformAccountID: 11, Platform: models.PlatformYouTube,
			ChannelID: "UCnew", Status: models.AccountStatusActive, Enabled: true,
		}},
		{ResolvedTargetEntry: deliveries.ResolvedTargetEntry{
			PlatformAccountID: 12, Platform: models.PlatformYouTube,
			ChannelID: "UCdisabled", Status: models.AccountStatusActive, Enabled: true,
		}},
		{ResolvedTargetEntry: deliveries.ResolvedTargetEntry{
			PlatformAccountID: 13, Platform: models.PlatformYouTube,
			ChannelID: "UCreauth", Status: models.AccountStatusReauthRequired, Enabled: true,
		}},
		{ResolvedTargetEntry: deliveries.ResolvedTargetEntry{
			PlatformAccountID: 14, Platform: "tiktok",
			ChannelID: "tt-new", Status: models.AccountStatusActive, Enabled: true,
		}},
	}
	if err := module.ensureCatalogDestinations(httptest.NewRequest("POST", "/", nil), 5, entries); err != nil {
		t.Fatalf("ensureCatalogDestinations: %v", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.CreatedRow == nil {
		t.Fatal("expected active, enabled YouTube channel to get a destination")
	}
	created := store.CreatedRow
	if created.WorkspaceID != 5 || created.PlatformAccountID != 11 || !created.Enabled || created.SourceSystem != veloxIntegrationSourceSystem {
		t.Fatalf("created destination = %+v", created)
	}
	if string(created.DefaultMetadata) != `{}` {
		t.Fatalf("default metadata = %s, want {}", created.DefaultMetadata)
	}
	if _, exists := store.ByIDMap["extdst_disabled"]; !exists {
		t.Fatal("automatic provisioning must preserve an operator-disabled destination")
	}
}

func TestValidationResponseOmitsCatalogOnlyFields(t *testing.T) {
	entries := convertResolvedEntries([]deliveries.ResolvedTargetEntry{{
		PlatformAccountID: 381,
		Platform:          models.PlatformYouTube,
		ChannelID:         "UCready",
		Status:            models.AccountStatusActive,
		Enabled:           true,
	}})
	body, err := json.Marshal(entries[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	wire := string(body)
	for _, forbidden := range []string{"can_post", "capabilities", "external_destination_id"} {
		if strings.Contains(wire, forbidden) {
			t.Fatalf("validation response leaked catalog field %q: %s", forbidden, wire)
		}
	}
}
