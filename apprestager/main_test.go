package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudfoundry/go-cfclient/v3/client"
	"github.com/cloudfoundry/go-cfclient/v3/config"
	"github.com/cloudfoundry/go-cfclient/v3/resource"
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

func TestRollingRestart(t *testing.T) {
	const timeout = 200 * time.Millisecond
	for _, tt := range []struct {
		name        string
		mode        string
		wantErr     string
		wantCancel  bool
		minDuration time.Duration
	}{
		{name: "deployed", mode: "deployed"},
		{name: "progress extends timeout", mode: "progress", minDuration: timeout},
		{name: "no progress", mode: "timeout", wantErr: "timed out", wantCancel: true},
		{name: "stalled poll", mode: "stalled poll", wantErr: "timed out", wantCancel: true},
		{name: "cancel failure", mode: "cancel error", wantErr: "cancel deployment", wantCancel: true},
		{name: "finalized canceled", mode: "canceled", wantErr: "CANCELED"},
		{name: "finalized superseded", mode: "superseded", wantErr: "SUPERSEDED"},
		{name: "create failure", mode: "create error", wantErr: "create deployment"},
		{name: "poll failure", mode: "poll error", wantErr: "get deployment"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var start time.Time
			var canceled atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/":
					fmt.Fprintf(w, `{"links":{"uaa":{"href":%q},"login":{"href":%q}}}`, "http://"+r.Host, "http://"+r.Host)
				case r.URL.Path == "/oauth/token":
					fmt.Fprint(w, `{"access_token":"test-token","token_type":"bearer","expires_in":3600}`)
				case r.Method == http.MethodPost && r.URL.Path == "/v3/deployments":
					var create resource.DeploymentCreate
					if err := json.NewDecoder(r.Body).Decode(&create); err != nil {
						t.Errorf("decode deployment request: %v", err)
					}
					if create.Relationships.App.Data == nil || create.Relationships.App.Data.GUID != "app-1" ||
						create.Droplet == nil || create.Droplet.GUID != "new-droplet" ||
						create.Strategy != "rolling" || create.Options == nil ||
						create.Options.MaxInFlight == nil || *create.Options.MaxInFlight != 1 {
						t.Errorf("unexpected deployment request: %+v", create)
					}
					if tt.mode == "create error" {
						http.Error(w, "create failed", http.StatusInternalServerError)
						return
					}
					start = time.Now()
					fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"ACTIVE","reason":"DEPLOYING","details":{"last_successful_healthcheck":"2026-01-01T00:00:00Z"}}}`)
				case r.Method == http.MethodGet && r.URL.Path == "/v3/deployments/deployment-1":
					switch tt.mode {
					case "stalled poll":
						<-r.Context().Done()
					case "poll error":
						http.Error(w, "poll failed", http.StatusInternalServerError)
					case "deployed":
						fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"FINALIZED","reason":"DEPLOYED"}}`)
					case "canceled", "superseded":
						fmt.Fprintf(w, `{"guid":"deployment-1","status":{"value":"FINALIZED","reason":%q}}`, strings.ToUpper(tt.mode))
					case "progress":
						if time.Since(start) >= timeout+timeout/4 {
							fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"FINALIZED","reason":"DEPLOYED"}}`)
						} else if time.Since(start) >= timeout/2 {
							fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"ACTIVE","reason":"DEPLOYING","details":{"last_successful_healthcheck":"2026-01-01T00:00:01Z"}}}`)
						} else {
							fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"ACTIVE","reason":"DEPLOYING","details":{"last_successful_healthcheck":"2026-01-01T00:00:00Z"}}}`)
						}
					default:
						fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"ACTIVE","reason":"DEPLOYING","details":{"last_successful_healthcheck":"2026-01-01T00:00:00Z"}}}`)
					}
				case r.Method == http.MethodPost && r.URL.Path == "/v3/deployments/deployment-1/actions/cancel":
					canceled.Store(true)
					if tt.mode == "cancel error" {
						http.Error(w, "cancel failed", http.StatusInternalServerError)
					} else {
						fmt.Fprint(w, `{}`)
					}
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.Error(w, "unexpected request", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			cfg, err := config.New(server.URL, config.ClientCredentials("test-client", "test-secret"))
			if err != nil {
				t.Fatal(err)
			}
			cfClient, err := client.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			err = rollingRestart(context.Background(), cfClient, "app-1", "new-droplet", timeout)
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if canceled.Load() != tt.wantCancel {
				t.Errorf("canceled = %v, want %v", canceled.Load(), tt.wantCancel)
			}
			if tt.minDuration > 0 && time.Since(start) < tt.minDuration {
				t.Errorf("deployment completed before %s", tt.minDuration)
			}
		})
	}
}

func TestRestageAppDropletHandling(t *testing.T) {
	for _, tt := range []struct {
		name        string
		state       string
		restart     bool
		wantRolling bool
	}{
		{name: "running restart", state: "STARTED", restart: true, wantRolling: true},
		{name: "running without restart", state: "STARTED"},
		{name: "stopped with restart", state: "STOPPED", restart: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var associated, deployed atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/":
					fmt.Fprintf(w, `{"links":{"uaa":{"href":%q},"login":{"href":%q}}}`, "http://"+r.Host, "http://"+r.Host)
				case r.URL.Path == "/oauth/token":
					fmt.Fprint(w, `{"access_token":"test-token","token_type":"bearer","expires_in":3600}`)
				case r.Method == http.MethodGet && r.URL.Path == "/v3/apps/app-1/packages":
					fmt.Fprint(w, `{"resources":[{"guid":"package-1","type":"bits","data":{}}]}`)
				case r.Method == http.MethodPost && r.URL.Path == "/v3/builds":
					fmt.Fprint(w, `{"guid":"build-1"}`)
				case r.Method == http.MethodGet && r.URL.Path == "/v3/builds/build-1":
					fmt.Fprint(w, `{"guid":"build-1","state":"STAGED","droplet":{"guid":"new-droplet"}}`)
				case r.Method == http.MethodPatch && r.URL.Path == "/v3/apps/app-1/relationships/current_droplet":
					associated.Store(true)
					fmt.Fprint(w, `{"data":{"guid":"new-droplet"}}`)
				case r.Method == http.MethodPost && r.URL.Path == "/v3/deployments":
					deployed.Store(true)
					var create resource.DeploymentCreate
					if err := json.NewDecoder(r.Body).Decode(&create); err != nil || create.Droplet == nil || create.Droplet.GUID != "new-droplet" {
						t.Errorf("unexpected deployment droplet: %+v, error: %v", create.Droplet, err)
					}
					fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"FINALIZED","reason":"DEPLOYED"}}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.Error(w, "unexpected request", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			cfg, err := config.New(server.URL, config.ClientCredentials("test-client", "test-secret"))
			if err != nil {
				t.Fatal(err)
			}
			cfClient, err := client.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			err = restageApp(0, context.Background(), cfClient, &resource.App{Resource: resource.Resource{GUID: "app-1"}, Name: "app", State: tt.state}, "org", "space", "old-droplet", "", "", tt.restart, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if deployed.Load() != tt.wantRolling || associated.Load() == tt.wantRolling {
				t.Errorf("deployed = %v, associated = %v, want rolling = %v", deployed.Load(), associated.Load(), tt.wantRolling)
			}
		})
	}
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
