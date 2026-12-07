package service

import (
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

func TestListEmergencyAuthAuditsIsFilteredAndBounded(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_audit_list?mode=memory&cache=shared")
	for _, row := range []model.EmergencyAuthAudit{
		{Username: "breakglass", Outcome: emergencyAuthOutcomeSuccess, Reason: "ldap_unavailable"},
		{Username: "breakglass", Outcome: emergencyAuthOutcomeDenied, Reason: "local_password_rejected"},
		{Username: "other", Outcome: emergencyAuthOutcomeDenied, Reason: "local_account_not_admin"},
	} {
		if err := DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	result, err := ListEmergencyAuthAudits(1, 1000, "breakglass", emergencyAuthOutcomeDenied)
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 1 || len(result.Audits) != 1 || result.Audits[0].Reason != "local_password_rejected" {
		t.Fatalf("unexpected filtered audit result: %+v", result)
	}
	if result.PageSize != 100 {
		t.Fatalf("page size was not capped: %d", result.PageSize)
	}
	if _, err := ListEmergencyAuthAudits(1, 20, "", "unknown"); err == nil {
		t.Fatal("invalid audit outcome was accepted")
	}
}
