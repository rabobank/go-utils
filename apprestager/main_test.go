package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudfoundry/go-cfclient/v3/client"
	"github.com/cloudfoundry/go-cfclient/v3/config"
)

const (
	orgList   = `{"resources":[{"guid":"org-1","name":"my-org"}]}`
	spaceList = `{"resources":[{"guid":"space-1","name":"my-space"},{"guid":"space-2","name":"my-space"}]}`
	appList   = `{"resources":[{"guid":"app-1","name":"my-app"}],"included":{"spaces":[{"guid":"space-1"}],"organizations":[{"guid":"org-1"}]}}`
)

type expectedRequest struct {
	path, query, response string
	status                int
}

func targetTestClient(t *testing.T, requests []expectedRequest) *client.Client {
	t.Helper()
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			fmt.Fprintf(w, `{"links":{"uaa":{"href":%q},"login":{"href":%q}}}`, "http://"+r.Host, "http://"+r.Host)
			return
		case "/oauth/token":
			fmt.Fprint(w, `{"access_token":"test-token","token_type":"bearer","expires_in":3600}`)
			return
		}
		index := int(count.Add(1)) - 1
		if index >= len(requests) {
			t.Errorf("unexpected request: %s", r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		want := requests[index]
		if r.Method != http.MethodGet || r.URL.Path != want.path {
			t.Errorf("request = %s %s, want GET %s", r.Method, r.URL.Path, want.path)
		}
		query, err := url.ParseQuery(want.query)
		if err != nil {
			t.Errorf("invalid expected query: %v", err)
		}
		if !reflect.DeepEqual(r.URL.Query(), query) {
			t.Errorf("%s query = %v, want %v", r.URL.Path, r.URL.Query(), query)
		}
		if want.status != 0 {
			w.WriteHeader(want.status)
		}
		fmt.Fprint(w, want.response)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		if got := int(count.Load()); got != len(requests) {
			t.Errorf("request count = %d, want %d", got, len(requests))
		}
	})
	cfg, err := config.New(server.URL, config.ClientCredentials("test-client", "test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	cfClient, err := client.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return cfClient
}

func TestListTargetAppsFilters(t *testing.T) {
	for _, tt := range []struct {
		name, org, space, app string
	}{
		{name: "unfiltered"},
		{name: "org", org: "my-org"},
		{name: "space", space: "my-space"},
		{name: "app", app: "my-app"},
		{name: "org and space", org: "my-org", space: "my-space"},
		{name: "org and app", org: "my-org", app: "my-app"},
		{name: "space and app", space: "my-space", app: "my-app"},
		{name: "all filters", org: "my-org", space: "my-space", app: "my-app"},
		{name: "blank filters", org: " \t", space: " ", app: "\t"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var requests []expectedRequest
			appQuery := "page=1&per_page=50&include=space.organization"
			orgQuery := ""
			if strings.TrimSpace(tt.org) != "" {
				requests = append(requests, expectedRequest{
					path: "/v3/organizations", query: "page=1&per_page=50&names=my-org", response: orgList,
				})
				orgQuery = "&organization_guids=org-1"
				appQuery += orgQuery
			}
			if strings.TrimSpace(tt.space) != "" {
				requests = append(requests, expectedRequest{
					path: "/v3/spaces", query: "page=1&per_page=50&names=my-space" + orgQuery, response: spaceList,
				})
				appQuery += "&space_guids=space-1,space-2"
			}
			if strings.TrimSpace(tt.app) != "" {
				appQuery += "&names=my-app"
			}
			requests = append(requests, expectedRequest{path: "/v3/apps", query: appQuery, response: appList})
			cfClient := targetTestClient(t, requests)
			apps, spaces, orgs, err := listTargetApps(context.Background(), cfClient, tt.org, tt.space, tt.app)
			if err != nil {
				t.Fatal(err)
			}
			if len(apps) != 1 || apps[0].GUID != "app-1" ||
				len(spaces) != 1 || spaces[0].GUID != "space-1" ||
				len(orgs) != 1 || orgs[0].GUID != "org-1" {
				t.Fatalf("unexpected results: apps=%v spaces=%v orgs=%v", apps, spaces, orgs)
			}
		})
	}
}

func TestListTargetAppsNoMatches(t *testing.T) {
	for _, tt := range []struct {
		name, org, space string
		requests         []expectedRequest
	}{
		{
			name: "missing org", org: "missing", space: "my-space",
			requests: []expectedRequest{
				{path: "/v3/organizations", query: "page=1&per_page=50&names=missing", response: `{"resources":[]}`},
			},
		},
		{
			name: "missing space", space: "missing",
			requests: []expectedRequest{
				{path: "/v3/spaces", query: "page=1&per_page=50&names=missing", response: `{"resources":[]}`},
			},
		},
		{
			name: "missing space in org", org: "my-org", space: "missing",
			requests: []expectedRequest{
				{path: "/v3/organizations", query: "page=1&per_page=50&names=my-org", response: orgList},
				{path: "/v3/spaces", query: "page=1&per_page=50&names=missing&organization_guids=org-1", response: `{"resources":[]}`},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfClient := targetTestClient(t, tt.requests)
			apps, spaces, orgs, err := listTargetApps(context.Background(), cfClient, tt.org, tt.space, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(apps) != 0 || len(spaces) != 0 || len(orgs) != 0 {
				t.Fatalf("expected no results, got apps=%v spaces=%v orgs=%v", apps, spaces, orgs)
			}
		})
	}
}

func TestListTargetAppsPagination(t *testing.T) {
	cfClient := targetTestClient(t, []expectedRequest{
		{path: "/v3/organizations", query: "page=1&per_page=50&names=my-org", response: orgList},
		{
			path: "/v3/spaces", query: "page=1&per_page=50&names=my-space&organization_guids=org-1",
			response: `{"resources":[{"guid":"space-1"}],"pagination":{"next":{"href":"http://example.test/v3/spaces?page=2&per_page=50"}}}`,
		},
		{
			path: "/v3/spaces", query: "page=2&per_page=50&names=my-space&organization_guids=org-1",
			response: `{"resources":[{"guid":"space-2"}]}`,
		},
		{
			path: "/v3/apps", query: "page=1&per_page=50&include=space.organization&names=my-app&organization_guids=org-1&space_guids=space-1,space-2",
			response: `{"resources":[{"guid":"app-1"}],"included":{},"pagination":{"next":{"href":"http://example.test/v3/apps?page=2&per_page=50"}}}`,
		},
		{
			path: "/v3/apps", query: "page=2&per_page=50&include=space.organization&names=my-app&organization_guids=org-1&space_guids=space-1,space-2",
			response: `{"resources":[{"guid":"app-2"}],"included":{}}`,
		},
	})
	apps, _, _, err := listTargetApps(context.Background(), cfClient, "my-org", "my-space", "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 || apps[0].GUID != "app-1" || apps[1].GUID != "app-2" {
		t.Fatalf("unexpected apps: %v", apps)
	}
}

func TestListTargetAppsErrors(t *testing.T) {
	for _, tt := range []struct {
		path, org, space, message string
	}{
		{path: "/v3/organizations", org: "my-org", message: `resolve org "my-org"`},
		{path: "/v3/spaces", space: "my-space", message: `resolve space "my-space"`},
		{path: "/v3/apps", message: "not authorized"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			query := "page=1&per_page=50"
			switch tt.path {
			case "/v3/organizations":
				query += "&names=my-org"
			case "/v3/spaces":
				query += "&names=my-space"
			case "/v3/apps":
				query += "&include=space.organization"
			}
			cfClient := targetTestClient(t, []expectedRequest{{
				path: tt.path, query: query, status: http.StatusForbidden,
				response: `{"errors":[{"code":10003,"title":"CF-NotAuthorized","detail":"not authorized"}]}`,
			}})
			_, _, _, err := listTargetApps(context.Background(), cfClient, tt.org, tt.space, "")
			if err == nil || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("error = %v, want error containing %q", err, tt.message)
			}
		})
	}
}
