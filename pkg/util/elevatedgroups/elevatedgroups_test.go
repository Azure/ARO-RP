package elevatedgroups

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

const (
	prodElevatedGroupID = "6302eaa2-7b5b-4e1e-baa1-d868c0f9b286"
	otherGroupID        = "00000000-0000-0000-0000-000000000000"
)

// fakeCredential implements azcore.TokenCredential without network access.
type fakeCredential struct {
	token string
	err   error
}

func (f fakeCredential) GetToken(_ context.Context, _ policy.TokenRequestOptions) (azcore.AccessToken, error) {
	if f.err != nil {
		return azcore.AccessToken{}, f.err
	}
	return azcore.AccessToken{Token: f.token}, nil
}

func newTestChecker(t *testing.T, do func(*http.Request) (*http.Response, error)) *GraphChecker {
	t.Helper()

	checker, err := NewGraphChecker(fakeCredential{token: "fake-token"}, "https://graph.microsoft.com", "https://graph.microsoft.com/.default", []string{prodElevatedGroupID})
	if err != nil {
		t.Fatal(err)
	}
	checker.do = do
	return checker
}

func jsonResponse(t *testing.T, status int, body string) *http.Response {
	t.Helper()

	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}
}

func TestGraphCheckerIsMember(t *testing.T) {
	for _, tt := range []struct {
		name    string
		body    string
		want    bool
		wantErr bool
	}{
		{
			name: "member when the elevated group id is returned",
			body: `{"value":["` + prodElevatedGroupID + `"]}`,
			want: true,
		},
		{
			name: "member when the elevated group id is returned among others",
			body: `{"value":["` + otherGroupID + `","` + prodElevatedGroupID + `"]}`,
			want: true,
		},
		{
			name: "match is case-insensitive",
			body: `{"value":["` + strings.ToUpper(prodElevatedGroupID) + `"]}`,
			want: true,
		},
		{
			name: "not a member when only other groups are returned",
			body: `{"value":["` + otherGroupID + `"]}`,
			want: false,
		},
		{
			name: "not a member when the value array is empty",
			body: `{"value":[]}`,
			want: false,
		},
		{
			name:    "malformed json is an error, not a silent no",
			body:    "not-json",
			wantErr: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checker := newTestChecker(t, func(*http.Request) (*http.Response, error) {
				return jsonResponse(t, http.StatusOK, tt.body), nil
			})

			member, err := checker.IsMember(context.Background(), "sre@redhat.com")
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if member != tt.want {
				t.Errorf("IsMember = %t, wanted %t", member, tt.want)
			}
		})
	}
}

func TestGraphCheckerRequestShape(t *testing.T) {
	for _, tt := range []struct {
		name     string
		userID   string
		wantPath string
	}{
		{
			name:     "upn with spaces is escaped",
			userID:   "user with spaces@redhat.com",
			wantPath: "/v1.0/users/user%20with%20spaces@redhat.com/checkMemberGroups",
		},
		{
			name:     "slashes in the user id cannot traverse the path",
			userID:   "../../v1.0/applications",
			wantPath: "/v1.0/users/..%2F..%2Fv1.0%2Fapplications/checkMemberGroups",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var gotReq *http.Request

			checker := newTestChecker(t, func(req *http.Request) (*http.Response, error) {
				gotReq = req
				return jsonResponse(t, http.StatusOK, `{"value":[]}`), nil
			})

			if _, err := checker.IsMember(context.Background(), tt.userID); err != nil {
				t.Fatal(err)
			}

			if gotReq.Method != http.MethodPost {
				t.Errorf("method = %s, wanted POST", gotReq.Method)
			}
			if gotReq.URL.EscapedPath() != tt.wantPath {
				t.Errorf("path = %s, wanted %s", gotReq.URL.EscapedPath(), tt.wantPath)
			}
			if got := gotReq.Header.Get("Authorization"); got != "Bearer fake-token" {
				t.Errorf("Authorization = %q, wanted Bearer fake-token", got)
			}
			if got := gotReq.Header.Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, wanted application/json", got)
			}

			body, err := io.ReadAll(gotReq.Body)
			if err != nil {
				t.Fatal(err)
			}
			var sent struct {
				GroupIDs []string `json:"groupIds"`
			}
			if err := json.Unmarshal(body, &sent); err != nil {
				t.Fatal(err)
			}
			if len(sent.GroupIDs) != 1 || sent.GroupIDs[0] != prodElevatedGroupID {
				t.Errorf("request groupIds = %v, wanted [%s]", sent.GroupIDs, prodElevatedGroupID)
			}
		})
	}
}

func TestGraphCheckerFailClosed(t *testing.T) {
	t.Run("token acquisition failure", func(t *testing.T) {
		checker, err := NewGraphChecker(fakeCredential{err: fmt.Errorf("no cert")}, "https://graph.microsoft.com", "https://graph.microsoft.com/.default", []string{prodElevatedGroupID})
		if err != nil {
			t.Fatal(err)
		}

		if _, err := checker.IsMember(context.Background(), "sre@redhat.com"); err == nil {
			t.Fatal("expected an error when the token cannot be acquired")
		}
	})

	t.Run("graph http error", func(t *testing.T) {
		checker := newTestChecker(t, func(*http.Request) (*http.Response, error) {
			return jsonResponse(t, http.StatusForbidden, `{"error":{"message":"insufficient privileges"}}`), nil
		})

		if _, err := checker.IsMember(context.Background(), "sre@redhat.com"); err == nil {
			t.Fatal("expected an error when Graph returns a non-200 status")
		}
	})

	t.Run("transport failure", func(t *testing.T) {
		checker := newTestChecker(t, func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("connection reset")
		})

		if _, err := checker.IsMember(context.Background(), "sre@redhat.com"); err == nil {
			t.Fatal("expected an error when the transport fails")
		}
	})

	t.Run("empty user id", func(t *testing.T) {
		checker := newTestChecker(t, func(*http.Request) (*http.Response, error) {
			t.Error("no request should be made for an empty user id")
			return nil, nil
		})

		if _, err := checker.IsMember(context.Background(), "  "); err == nil {
			t.Fatal("expected an error for an empty user id")
		}
	})
}

func TestNewGraphCheckerValidation(t *testing.T) {
	for _, tt := range []struct {
		name          string
		credential    azcore.TokenCredential
		graphEndpoint string
		scope         string
		groupIDs      []string
		wantErr       string
	}{
		{
			name:          "nil credential",
			graphEndpoint: "https://graph.microsoft.com",
			scope:         "https://graph.microsoft.com/.default",
			groupIDs:      []string{prodElevatedGroupID},
			wantErr:       "credential cannot be nil",
		},
		{
			name:       "empty endpoint",
			credential: fakeCredential{},
			scope:      "https://graph.microsoft.com/.default",
			groupIDs:   []string{prodElevatedGroupID},
			wantErr:    "graphEndpoint cannot be empty",
		},
		{
			name:          "empty scope",
			credential:    fakeCredential{},
			graphEndpoint: "https://graph.microsoft.com",
			groupIDs:      []string{prodElevatedGroupID},
			wantErr:       "scope cannot be empty",
		},
		{
			name:          "no group ids",
			credential:    fakeCredential{},
			graphEndpoint: "https://graph.microsoft.com",
			scope:         "https://graph.microsoft.com/.default",
			wantErr:       "at least one elevated group ID",
		},
		{
			name:          "invalid group id",
			credential:    fakeCredential{},
			graphEndpoint: "https://graph.microsoft.com",
			scope:         "https://graph.microsoft.com/.default",
			groupIDs:      []string{"not-a-uuid"},
			wantErr:       "invalid elevated group ID",
		},
		{
			name:          "too many group ids",
			credential:    fakeCredential{},
			graphEndpoint: "https://graph.microsoft.com",
			scope:         "https://graph.microsoft.com/.default",
			groupIDs:      make([]string, maxGraphGroups+1),
			wantErr:       "at most",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewGraphChecker(tt.credential, tt.graphEndpoint, tt.scope, tt.groupIDs)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("NewGraphChecker error = %v, wanted it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseGroupIDs(t *testing.T) {
	for _, tt := range []struct {
		name    string
		in      string
		want    []string
		wantErr bool
	}{
		{
			name: "empty input yields no groups",
			in:   "",
			want: nil,
		},
		{
			name: "whitespace-only input yields no groups",
			in:   "   ",
			want: nil,
		},
		{
			name: "single group id",
			in:   prodElevatedGroupID,
			want: []string{prodElevatedGroupID},
		},
		{
			name: "multiple group ids with surrounding spaces",
			in:   " " + prodElevatedGroupID + " , " + otherGroupID + " ",
			want: []string{prodElevatedGroupID, otherGroupID},
		},
		{
			name:    "invalid group id",
			in:      prodElevatedGroupID + ",ame-aro-portal-elevated",
			wantErr: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseGroupIDs(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("ParseGroupIDs = %v, wanted %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("ParseGroupIDs[%d] = %q, wanted %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}
