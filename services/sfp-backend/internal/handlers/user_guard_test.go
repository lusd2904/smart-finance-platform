package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
)

// FIX 2026-11-22 (S9a) 回归测试。
func TestValidatePasswordPolicy(t *testing.T) {
	if err := validatePassword("alice", "Abcdef12"); err != nil {
		t.Fatalf("expected strong password accepted, got %v", err)
	}
	for _, pwd := range []string{"Ab1!", "abcdefgh", "ABCDEFGH", "12345678", "abcd1234"} {
		if err := validatePassword("bob", pwd); err == nil {
			t.Fatalf("expected %q rejected", pwd)
		}
	}
	if err := validatePassword("alice", "xAlice123"); err == nil {
		t.Fatal("password containing user name must be rejected")
	}
}

func TestGuardRoleManageBlocksNonAdminPrivilegeEscalation(t *testing.T) {
	s := &Server{}
	nonAdmin := &auth.User{UserID: 9, UserName: "analyst", Admin: false}
	ctx := auth.WithUser(context.Background(), nonAdmin)

	req := httptest.NewRequest(http.MethodPost, "/system/role", nil).WithContext(ctx)
	// 1) Non-admin cannot create/update a role with roleKey=admin
	if s.guardRoleManage(httptest.NewRecorder(), req, nil, "admin", "3", nil) {
		t.Fatal("non-admin must not set roleKey=admin")
	}
	// 2) Non-admin cannot set dataScope=1 (all data)
	if s.guardRoleManage(httptest.NewRecorder(), req, nil, "custom_role", "1", nil) {
		t.Fatal("non-admin must not set dataScope=1")
	}
	// 2b) Non-admin cannot set unknown dataScope=9
	if s.guardRoleManage(httptest.NewRecorder(), req, nil, "custom_role", "9", nil) {
		t.Fatal("non-admin must not set unknown dataScope=9")
	}
	// 3) Non-admin cannot mutate adminRoleID=1
	if s.guardRoleManage(httptest.NewRecorder(), req, []int64{1}, "custom_role", "3", nil) {
		t.Fatal("non-admin must not manage roleId=1")
	}
	// 4) Non-admin normal role change passes basic checks
	if !s.guardRoleManage(httptest.NewRecorder(), req, nil, "custom_role", "3", nil) {
		t.Fatal("expected normal non-admin role creation to pass guard")
	}

	// 5) Admin can manage any role
	adminUser := &auth.User{UserID: 1, UserName: "admin", Admin: true}
	reqAdmin := httptest.NewRequest(http.MethodPost, "/system/role", nil).WithContext(auth.WithUser(context.Background(), adminUser))
	if !s.guardRoleManage(httptest.NewRecorder(), reqAdmin, []int64{1}, "admin", "1", []int64{100}) {
		t.Fatal("admin should pass role manage guard")
	}
}
