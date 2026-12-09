package auth

import (
	"net/http/httptest"
	"testing"
)

func TestParsingPermissionsAndSystemLogs(t *testing.T) {
	u := User{Role: "player", Permissions: []string{"parsing"}}
	if !u.Can("parsing-errors") || !u.Can("parsing-logs") {
		t.Fatal("право парсинга должно давать доступ к ошибкам и журналу")
	}
	if u.Can("system-logs") {
		t.Fatal("логи сервера доступны только администратору")
	}
	if !(User{Role: "admin"}).Can("system-logs") {
		t.Fatal("администратор не видит логи")
	}
}

func TestAnalysisSectionPermissions(t *testing.T) {
	analyst := User{Permissions: []string{"analysis"}}
	parser := User{Permissions: []string{"parsing"}}

	for _, path := range []string{"analysis/settings", "analysis/runs", "analysis/popularity"} {
		req := httptest.NewRequest("GET", "/api/v1/"+path, nil)
		section := requiredSection(req.Method, path)
		if section != "analysis" || !allowedSection(analyst, section, req) || allowedSection(parser, section, req) {
			t.Errorf("неверное право для %s: %q", path, section)
		}
	}
}
