package apprestager

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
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

func TestApplyEnvDefaults(t *testing.T) {
	newFlags := func(t *testing.T, args ...string) *flag.FlagSet {
		t.Helper()
		flags := flag.NewFlagSet("test", flag.ContinueOnError)
		flags.String("cf-api-addr", "", "")
		flags.String("cfenv", "", "")
		flags.String("cf-user", "", "")
		flags.String("cf-password", "", "")
		flags.String("buildpack-name", "", "")
		flags.String("buildpack-version", "", "")
		flags.String("org", "", "")
		flags.String("space", "", "")
		flags.String("app", "", "")
		flags.Int("concurrency", 4, "")
		flags.Bool("restart", false, "")
		flags.Duration("deploymentTimeout", 3*time.Minute, "")
		flags.String("spaceConfigLocation", "", "")
		flags.Bool("sendEmailsForFailures", true, "")
		if err := flags.Parse(args); err != nil {
			t.Fatal(err)
		}
		return flags
	}
	t.Run("all settings", func(t *testing.T) {
		flags := newFlags(t)
		env := map[string]string{
			"CF_API_ADDR":              "https://api.example.test",
			"CFENV":                    "production",
			"CF_USER":                  "test-user",
			"CF_PASSWORD":              "test-password",
			"BUILDPACK_NAME":           "java_buildpack",
			"BUILDPACK_VERSION":        "current",
			"ORG":                      "org",
			"SPACE":                    "space",
			"APP":                      "app",
			"CONCURRENCY":              "7",
			"RESTART":                  "true",
			"DEPLOYMENT_TIMEOUT":       "5m",
			"SPACE_CONFIG_LOCATION":    "/config",
			"SEND_EMAILS_FOR_FAILURES": "false",
		}
		if err := applyEnvDefaults(flags, func(key string) (string, bool) { value, ok := env[key]; return value, ok }); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{
			"cf-api-addr": "https://api.example.test", "cf-user": "test-user", "cf-password": "test-password",
			"cfenv":          "production",
			"buildpack-name": "java_buildpack", "buildpack-version": "current", "org": "org",
			"space": "space", "app": "app", "concurrency": "7",
			"restart": "true", "deploymentTimeout": "5m0s",
			"spaceConfigLocation":   "/config",
			"sendEmailsForFailures": "false",
		} {
			if got := flags.Lookup(name).Value.String(); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
	})
	t.Run("explicit flags override environment", func(t *testing.T) {
		flags := newFlags(t, "-cf-api-addr=https://cli.example.test", "-cfenv=cli-env", "-cf-user=cli-user", "-cf-password=cli-password", "-buildpack-name=", "-concurrency=2", "-restart=false", "-deploymentTimeout=1m", "-spaceConfigLocation=/cli-config", "-sendEmailsForFailures=false")
		env := map[string]string{
			"CF_API_ADDR": "https://env.example.test", "CF_USER": "env-user", "CF_PASSWORD": "env-password",
			"CFENV":          "env-env",
			"BUILDPACK_NAME": "java", "CONCURRENCY": "invalid",
			"RESTART": "true", "DEPLOYMENT_TIMEOUT": "5m",
			"SPACE_CONFIG_LOCATION":    "/env-config",
			"SEND_EMAILS_FOR_FAILURES": "true",
		}
		if err := applyEnvDefaults(flags, func(key string) (string, bool) { value, ok := env[key]; return value, ok }); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{
			"cf-api-addr": "https://cli.example.test", "cf-user": "cli-user", "cf-password": "cli-password",
			"cfenv":          "cli-env",
			"buildpack-name": "", "concurrency": "2", "restart": "false", "deploymentTimeout": "1m0s",
			"spaceConfigLocation":   "/cli-config",
			"sendEmailsForFailures": "false",
		} {
			if got := flags.Lookup(name).Value.String(); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
	})
	t.Run("unset values retain defaults", func(t *testing.T) {
		flags := newFlags(t)
		if err := applyEnvDefaults(flags, func(string) (string, bool) { return "", false }); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{"concurrency": "4", "restart": "false", "deploymentTimeout": "3m0s", "sendEmailsForFailures": "true"} {
			if got := flags.Lookup(name).Value.String(); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
	})
	for _, key := range []string{"CONCURRENCY", "RESTART", "DEPLOYMENT_TIMEOUT", "SEND_EMAILS_FOR_FAILURES"} {
		t.Run("invalid "+key, func(t *testing.T) {
			flags := newFlags(t)
			err := applyEnvDefaults(flags, func(name string) (string, bool) { return "invalid", name == key })
			if err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("error = %v, want invalid %s", err, key)
			}
		})
	}
}

func TestConfigFromCredentialsMissing(t *testing.T) {
	for _, tt := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "api address", env: map[string]string{}, want: "CF_API_ADDR"},
		{name: "user", env: map[string]string{"CF_API_ADDR": "https://api.example.test"}, want: "CF_USER"},
		{name: "password", env: map[string]string{"CF_API_ADDR": "https://api.example.test", "CF_USER": "user"}, want: "CF_PASSWORD"},
		{name: "blank password", env: map[string]string{"CF_API_ADDR": "https://api.example.test", "CF_USER": "user", "CF_PASSWORD": " "}, want: "CF_PASSWORD"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := configFromCredentials(tt.env["CF_API_ADDR"], tt.env["CF_USER"], tt.env["CF_PASSWORD"])
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %s", err, tt.want)
			}
		})
	}
}

func TestConfigFromCredentialsAuthenticationFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = fmt.Fprintf(w, `{"links":{"uaa":{"href":%q},"login":{"href":%q}}}`, "http://"+r.Host, "http://"+r.Host)
		case "/oauth/token":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `{"error":"invalid_grant"}`)
		default:
			t.Errorf("unexpected request: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	env := map[string]string{"CF_API_ADDR": server.URL, "CF_USER": "test-user", "CF_PASSWORD": "test-password"}
	cfg, err := configFromCredentials(env["CF_API_ADDR"], env["CF_USER"], env["CF_PASSWORD"])
	if err == nil {
		_, err = client.New(cfg)
	}
	if err == nil {
		t.Fatal("expected authentication error")
	}
	if strings.Contains(err.Error(), env["CF_PASSWORD"]) {
		t.Fatal("authentication error contains password")
	}
}

func TestCurrentBuildpackVersions(t *testing.T) {
	cfClient := targetTestClient(t, []expectedRequest{
		{
			path: "/v3/buildpacks", query: "page=1&per_page=50",
			response: `{"resources":[
				{"name":"java_buildpack","filename":"java-buildpack-offline-cflinuxfs5-v5.1.4.zip"},
				{"name":"go_buildpack","filename":"go_buildpack-cached-cflinuxfs5-v1.11.2.zip"},
				{"name":"nodejs_buildpack","filename":"nodejs_buildpack-cached-cflinuxfs5-v1.9.8.zip"},
				{"name":"python_buildpack","filename":"python_buildpack-cached-cflinuxfs5-v1.9.9.zip"},
				{"name":"binary_buildpack","filename":"binary_buildpack-cached-cflinuxfs5-v1.1.20.zip"},
				{"name":"ruby_buildpack","filename":"ruby_buildpack-cflinuxfs4-v1.2.3-rc.1.zip"},
				{"name":"same_buildpack","filename":"same_buildpack-cflinuxfs4-v2.0.0.zip"},
				{"name":"conflict_buildpack","filename":"conflict_buildpack-cflinuxfs4-v1.0.0.zip"},
				{"name":"missing_buildpack","filename":"missing_buildpack-v1.0.0.zip"},
				{"name":"bad_buildpack","filename":"bad_buildpack.zip"}
			],"pagination":{"next":{"href":"http://example.test/v3/buildpacks?page=2&per_page=50"}}}`,
		},
		{
			path: "/v3/buildpacks", query: "page=2&per_page=50",
			response: `{"resources":[
				{"name":"same_buildpack","filename":"same_buildpack-cflinuxfs5-v2.0.0.zip"},
				{"name":"conflict_buildpack","filename":"conflict_buildpack-cflinuxfs5-v2.0.0.zip"},
				{"name":"missing_buildpack","filename":null},
				{"name":"other_buildpack","filename":"other_buildpack-cflinuxfs5-v3.4.5.zip"},
				{"name":""}
			]}`,
		},
	})
	versions, err := (buildpackVersionLookup{ctx: context.Background(), cfClient: cfClient}).currentBuildpackVersions()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"java_buildpack":   "5.1.4",
		"go_buildpack":     "1.11.2",
		"nodejs_buildpack": "1.9.8",
		"python_buildpack": "1.9.9",
		"binary_buildpack": "1.1.20",
		"ruby_buildpack":   "1.2.3-rc.1",
		"same_buildpack":   "2.0.0",
		"other_buildpack":  "3.4.5",
	}
	if !reflect.DeepEqual(versions, want) {
		t.Errorf("versions = %v, want %v", versions, want)
	}
}

func TestCurrentBuildpackVersionsListError(t *testing.T) {
	cfClient := targetTestClient(t, []expectedRequest{{
		path: "/v3/buildpacks", query: "page=1&per_page=50", status: http.StatusForbidden,
		response: `{"errors":[{"code":10003,"title":"CF-NotAuthorized","detail":"not authorized"}]}`,
	}})
	_, err := (buildpackVersionLookup{ctx: context.Background(), cfClient: cfClient}).currentBuildpackVersions()
	if err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("error = %v, want authorization error", err)
	}
}

func TestOutdatedCurrentBuildpack(t *testing.T) {
	versions := map[string]string{"java_buildpack": "5.1.4", "ruby_buildpack": "2.0.0"}
	for _, tt := range []struct {
		name, response, wantName, wantVersion string
		status                                int
		wantErr                               bool
		wantFound                             bool
	}{
		{
			name: "all current",
			response: `{"guid":"droplet-1","buildpacks":[
				{"name":"java_buildpack","version":"5.1.4"},
				{"name":"ruby_buildpack","version":"2.0.0"}]}`,
		},
		{
			name: "second buildpack outdated",
			response: `{"guid":"droplet-1","buildpacks":[
				{"name":"java_buildpack","version":"5.1.4"},
				{"name":"ruby_buildpack","version":"1.0.0"}]}`,
			wantName: "ruby_buildpack", wantVersion: "2.0.0", wantFound: true,
		},
		{
			name: "name fallback",
			response: `{"guid":"droplet-1","buildpacks":[
				{"buildpack_name":"JAVA_BUILDPACK","version":"5.0.0"}]}`,
			wantName: "JAVA_BUILDPACK", wantVersion: "5.1.4", wantFound: true,
		},
		{
			name:     "unknown buildpack",
			response: `{"guid":"droplet-1","buildpacks":[{"name":"custom","version":"1.0.0"}]}`,
			wantName: "custom", wantFound: true,
		},
		{
			name:     "missing droplet version",
			response: `{"guid":"droplet-1","buildpacks":[{"name":"java_buildpack"}]}`,
			wantName: "java_buildpack", wantVersion: "5.1.4", wantFound: true,
		},
		{
			name:      "missing buildpack name",
			response:  `{"guid":"droplet-1","buildpacks":[{"version":"1.0.0"}]}`,
			wantFound: true,
		},
		{
			name: "unknown after current buildpack",
			response: `{"guid":"droplet-1","buildpacks":[
				{"name":"java_buildpack","version":"5.1.4"},{"name":"custom","version":"1.0.0"}]}`,
			wantName: "custom", wantFound: true,
		},
		{name: "missing droplet", status: http.StatusNotFound, response: `{"errors":[{"title":"CF-ResourceNotFound","detail":"not found"}]}`},
		{name: "server error", status: http.StatusForbidden, response: `{"errors":[{"title":"CF-NotAuthorized","detail":"not authorized"}]}`, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfClient := targetTestClient(t, []expectedRequest{{
				path: "/v3/apps/app-1/droplets/current", response: tt.response, status: tt.status,
			}})
			app := &resource.App{Resource: resource.Resource{GUID: "app-1"}, Name: "app"}
			guid, name, version, found, err := outdatedCurrentBuildpack(context.Background(), cfClient, app, versions)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
			if name != tt.wantName || version != tt.wantVersion || found != tt.wantFound {
				t.Fatalf("guid=%q name=%q version=%q found=%v", guid, name, version, found)
			}
			if found && guid != "droplet-1" {
				t.Errorf("droplet GUID = %q, want droplet-1", guid)
			}
		})
	}
}

func TestMainCurrentBuildpacks(t *testing.T) {
	if os.Getenv("APPRESTAGER_TEST_MAIN") == "1" {
		flag.CommandLine = flag.NewFlagSet("apprestager", flag.ExitOnError)
		os.Args = []string{"apprestager"}
		if os.Getenv("APPRESTAGER_TEST_USE_ENV") != "1" {
			os.Args = append(os.Args, "-buildpack-version=current")
		}
		if name := os.Getenv("APPRESTAGER_TEST_NAME"); name != "" {
			os.Args = append(os.Args, "-buildpack-name="+name)
		}
		if api := os.Getenv("APPRESTAGER_TEST_CREDENTIAL_FLAGS"); api != "" {
			os.Args = append(os.Args, "-cf-api-addr="+api, "-cf-user=test-user", "-cf-password=test-password")
		}
		main()
		os.Exit(0)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			_, _ = fmt.Fprintf(w, `{"links":{"uaa":{"href":%q},"login":{"href":%q}}}`, "http://"+r.Host, "http://"+r.Host)
		case "/oauth/token":
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse token request: %v", err)
			}
			if r.Form.Get("grant_type") != "password" || r.Form.Get("username") != "test-user" || r.Form.Get("password") != "test-password" {
				t.Error("token request does not contain expected password-grant credentials")
				http.Error(w, "invalid grant", http.StatusBadRequest)
				return
			}
			_, _ = fmt.Fprint(w, `{"access_token":"test-token","token_type":"bearer","expires_in":3600}`)
		case "/v3/buildpacks":
			_, _ = fmt.Fprint(w, `{"resources":[
				{"name":"java_buildpack","filename":"java_buildpack-cflinuxfs5-v5.1.4.zip"},
				{"name":"ruby_buildpack","filename":"ruby_buildpack-cflinuxfs5-v2.0.0.zip"},
				{"name":"unknown_buildpack","filename":null}]}`)
		case "/v3/apps":
			_, _ = fmt.Fprint(w, `{"resources":[{"guid":"java-old","name":"java-old"},{"guid":"ruby-old","name":"ruby-old"},{"guid":"current","name":"current"},{"guid":"unknown","name":"unknown"},{"guid":"no-version","name":"no-version"}],"included":{}}`)
		case "/v3/apps/java-old/droplets/current":
			_, _ = fmt.Fprint(w, `{"guid":"d1","buildpacks":[{"name":"java_buildpack","version":"5.0.0"}]}`)
		case "/v3/apps/ruby-old/droplets/current":
			_, _ = fmt.Fprint(w, `{"guid":"d2","buildpacks":[{"name":"ruby_buildpack","version":"1.0.0"}]}`)
		case "/v3/apps/current/droplets/current":
			_, _ = fmt.Fprint(w, `{"guid":"d3","buildpacks":[{"name":"java_buildpack","version":"5.1.4"},{"name":"ruby_buildpack","version":"2.0.0"}]}`)
		case "/v3/apps/unknown/droplets/current":
			_, _ = fmt.Fprint(w, `{"guid":"d4","buildpacks":[{"name":"unknown_buildpack","version":"1.0.0"}]}`)
		case "/v3/apps/no-version/droplets/current":
			_, _ = fmt.Fprint(w, `{"guid":"d5","buildpacks":[{"name":"java_buildpack"}]}`)
		case "/v3/apps/java-old/packages", "/v3/apps/ruby-old/packages", "/v3/apps/unknown/packages", "/v3/apps/no-version/packages":
			_, _ = fmt.Fprint(w, `{"resources":[]}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	for _, tt := range []struct {
		name               string
		buildpack          string
		useEnv             bool
		useCredentialFlags bool
		want               []string
		wantErr            bool
	}{
		{
			name: "all buildpacks",
			want: []string{"restaging 4 apps", "restaging //java-old", "buildpack=java_buildpack desired-version=5.1.4",
				"restaging //ruby-old", "buildpack=ruby_buildpack desired-version=2.0.0", "restaging //unknown", "restaging //no-version", "0 restages performed, 4 restages failed"},
		},
		{
			name: "environment version", useEnv: true,
			want: []string{"restaging 4 apps", "buildpack=java_buildpack desired-version=5.1.4", "buildpack=ruby_buildpack desired-version=2.0.0"},
		},
		{
			name: "credential flag overrides", useCredentialFlags: true,
			want: []string{"restaging 4 apps", "buildpack=java_buildpack desired-version=5.1.4"},
		},
		{
			name: "named buildpack", buildpack: "java_buildpack",
			want: []string{`resolved current version of buildpack "java_buildpack" to "5.1.4"`,
				"restaging 2 apps", "restaging //java-old", "restaging //no-version", "buildpack=java_buildpack desired-version=5.1.4", "0 restages performed, 2 restages failed"},
		},
		{name: "unknown installed version", buildpack: "unknown_buildpack", want: []string{"no unambiguous current version found", "restaging 1 apps", "restaging //unknown", "0 restages performed, 1 restages failed"}},
		{name: "missing buildpack", buildpack: "missing", want: []string{"no unambiguous current version found", "no apps matched"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestMainCurrentBuildpacks$")
			cmd.Env = append(os.Environ(), "APPRESTAGER_TEST_MAIN=1", "APPRESTAGER_TEST_NAME="+tt.buildpack, "CF_HOME="+t.TempDir(), "CF_API_ADDR="+server.URL, "CF_USER=test-user", "CF_PASSWORD=test-password")
			if tt.useCredentialFlags {
				cmd.Env = append(cmd.Env, "APPRESTAGER_TEST_CREDENTIAL_FLAGS="+server.URL, "CF_API_ADDR=not-a-url", "CF_USER=wrong-user", "CF_PASSWORD=wrong-password")
			}
			if tt.useEnv {
				cmd.Env = append(cmd.Env, "APPRESTAGER_TEST_USE_ENV=1", "BUILDPACK_VERSION=current")
			}
			output, err := cmd.CombinedOutput()
			if (err != nil) != tt.wantErr {
				t.Fatalf("run apprestager: %v\n%s", err, output)
			}
			for _, want := range tt.want {
				if !strings.Contains(string(output), want) {
					t.Errorf("output missing %q:\n%s", want, output)
				}
			}
			if strings.Contains(string(output), "restaging //current ") {
				t.Errorf("current app should not be restaged:\n%s", output)
			}
		})
	}
}

func TestMainConcurrentSuccessCounts(t *testing.T) {
	var arrivals atomic.Int32
	ready := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/":
			_, _ = fmt.Fprintf(w, `{"links":{"uaa":{"href":%q},"login":{"href":%q}}}`, "http://"+r.Host, "http://"+r.Host)
		case r.URL.Path == "/oauth/token":
			_, _ = fmt.Fprint(w, `{"access_token":"test-token","token_type":"bearer","expires_in":3600}`)
		case r.URL.Path == "/v3/buildpacks":
			_, _ = fmt.Fprint(w, `{"resources":[{"name":"java","filename":"java-v2.0.0.zip"}]}`)
		case r.URL.Path == "/v3/apps":
			_, _ = fmt.Fprint(w, `{"resources":[{"guid":"a","name":"a"},{"guid":"b","name":"b"},{"guid":"c","name":"c"},{"guid":"failure","name":"failure"}],"included":{}}`)
		case strings.HasSuffix(r.URL.Path, "/droplets/current"):
			_, _ = fmt.Fprint(w, `{"guid":"old","buildpacks":[{"name":"java","version":"1.0.0"}]}`)
		case r.URL.Path == "/v3/apps/failure/packages":
			_, _ = fmt.Fprint(w, `{"resources":[]}`)
		case strings.HasSuffix(r.URL.Path, "/packages"):
			_, _ = fmt.Fprint(w, `{"resources":[{"guid":"package","type":"bits","data":{}}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v3/builds":
			_, _ = fmt.Fprint(w, `{"guid":"build"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v3/builds/build":
			_, _ = fmt.Fprint(w, `{"guid":"build","state":"STAGED","droplet":{"guid":"new"}}`)
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/relationships/current_droplet"):
			if arrivals.Add(1) == 3 {
				close(ready)
			}
			select {
			case <-ready:
				_, _ = fmt.Fprint(w, `{"data":{"guid":"new"}}`)
			case <-r.Context().Done():
			}
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMainCurrentBuildpacks$")
	cmd.Env = append(os.Environ(),
		"APPRESTAGER_TEST_MAIN=1", "APPRESTAGER_TEST_NAME=", "APPRESTAGER_TEST_USE_ENV=",
		"APPRESTAGER_TEST_CREDENTIAL_FLAGS=", "CF_HOME="+t.TempDir(),
		"CF_API_ADDR="+server.URL, "CF_USER=test-user", "CF_PASSWORD=test-password",
		"CONCURRENCY=4", "ORG=", "SPACE=", "APP=", "BUILDPACK_NAME=", "RESTART=false", "DEPLOYMENT_TIMEOUT=1m",
		"SPACE_CONFIG_LOCATION=", "SEND_EMAILS_FOR_FAILURES=false")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run apprestager: %v\n%s", err, output)
	}
	matches := regexp.MustCompile(`(\d+) - completed restage //([abc])\b`).FindAllStringSubmatch(string(output), -1)
	if len(matches) != 3 {
		t.Fatalf("got %d completion logs, want 3:\n%s", len(matches), output)
	}
	seen := make(map[string]bool)
	for i, match := range matches {
		if match[1] != fmt.Sprint(i+1) || seen[match[2]] {
			t.Errorf("unexpected completion log %q", match[0])
		}
		seen[match[2]] = true
	}
	if !strings.Contains(string(output), "3 restages performed, 1 restages failed") {
		t.Errorf("unexpected summary:\n%s", output)
	}
}

func TestMainFailureEmails(t *testing.T) {
	for _, mode := range []string{"restage failure", "restart failure", "success", "missing contact", "emails disabled", "emails disabled invalid config"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			contact := "team@example.test"
			if mode == "missing contact" {
				contact = ""
			}
			if err := os.WriteFile(filepath.Join(root, "spaceConfig.yml"), []byte("org: org\nspace: space\nmetadata:\n  contact: "+contact+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/":
					_, _ = fmt.Fprintf(w, `{"links":{"uaa":{"href":%q},"login":{"href":%q}}}`, "http://"+r.Host, "http://"+r.Host)
				case "/oauth/token":
					_, _ = fmt.Fprint(w, `{"access_token":"test-token","token_type":"bearer","expires_in":3600}`)
				case "/v3/buildpacks":
					_, _ = fmt.Fprint(w, `{"resources":[{"name":"java_buildpack","filename":"java-v2.0.0.zip"}]}`)
				case "/v3/apps":
					_, _ = fmt.Fprint(w, `{"resources":[{"guid":"app-1","name":"app","state":"STARTED","relationships":{"space":{"data":{"guid":"space-1"}}}}],"included":{"spaces":[{"guid":"space-1","name":"space","relationships":{"organization":{"data":{"guid":"org-1"}}}}],"organizations":[{"guid":"org-1","name":"org"}]}}`)
				case "/v3/apps/app-1/droplets/current":
					_, _ = fmt.Fprint(w, `{"guid":"old-droplet","buildpacks":[{"name":"java_buildpack","version":"1.0.0"}]}`)
				case "/v3/apps/app-1/packages":
					if mode == "restage failure" || mode == "missing contact" || strings.HasPrefix(mode, "emails disabled") {
						_, _ = fmt.Fprint(w, `{"resources":[]}`)
					} else {
						_, _ = fmt.Fprint(w, `{"resources":[{"guid":"package-1","type":"bits","data":{}}]}`)
					}
				case "/v3/builds":
					_, _ = fmt.Fprint(w, `{"guid":"build-1"}`)
				case "/v3/builds/build-1":
					_, _ = fmt.Fprint(w, `{"guid":"build-1","state":"STAGED","droplet":{"guid":"new-droplet"}}`)
				case "/v3/deployments":
					if mode == "restart failure" {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = fmt.Fprint(w, `{"errors":[{"title":"CF-DeploymentFailed","detail":"deployment rejected"}]}`)
					} else {
						_, _ = fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"FINALIZED","reason":"DEPLOYED"}}`)
					}
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.Error(w, "unexpected request", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			cmd := exec.Command(os.Args[0], "-test.run=^TestMainCurrentBuildpacks$")
			cmd.Env = append(os.Environ(),
				"APPRESTAGER_TEST_MAIN=1", "APPRESTAGER_TEST_NAME=", "APPRESTAGER_TEST_USE_ENV=",
				"APPRESTAGER_TEST_CREDENTIAL_FLAGS=", "CF_HOME="+t.TempDir(),
				"CF_API_ADDR="+server.URL, "CF_USER=test-user", "CF_PASSWORD=test-password",
				"SPACE_CONFIG_LOCATION="+root, "RESTART=true", "SEND_EMAILS_FOR_FAILURES=true", "CFENV=production")
			if strings.HasPrefix(mode, "emails disabled") {
				cmd.Env = append(cmd.Env, "SEND_EMAILS_FOR_FAILURES=false")
			}
			if mode == "emails disabled invalid config" {
				cmd.Env = append(cmd.Env, "SPACE_CONFIG_LOCATION="+filepath.Join(root, "missing"))
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("run apprestager: %v\n%s", err, &stderr)
			}
			if mode == "success" || mode == "missing contact" || strings.HasPrefix(mode, "emails disabled") {
				if stdout.Len() != 0 {
					t.Fatalf("unexpected mail output: %s", &stdout)
				}
				if mode == "missing contact" && !strings.Contains(stderr.String(), "no metadata.contact configured for org/space") {
					t.Fatalf("missing notification error: %s", &stderr)
				}
				if strings.HasPrefix(mode, "emails disabled") &&
					(!strings.Contains(stderr.String(), "1 restages failed") || strings.Contains(stderr.String(), "failed to prepare failure email")) {
					t.Fatalf("unexpected disabled notification behavior: %s", &stderr)
				}
				return
			}
			var messages []map[string]string
			if err := json.Unmarshal(stdout.Bytes(), &messages); err != nil {
				t.Fatalf("invalid mail JSON: %v\nstdout: %s\nstderr: %s", err, &stdout, &stderr)
			}
			if len(messages) != 1 {
				t.Fatalf("got %d emails, want 1", len(messages))
			}
			message := messages[0]
			wantError := "no READY package"
			if mode == "restart failure" {
				wantError = "rolling restart app app failed"
			}
			if len(message) != 4 || message["to"] != contact ||
				!strings.Contains(message["subject"], "org/space/app") ||
				!strings.Contains(message["subject"], "[production]") ||
				!strings.Contains(message["message"], "CF environment: production") ||
				!strings.Contains(message["message"], wantError) {
				t.Errorf("unexpected mail: %v", message)
			}
		})
	}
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
					_, _ = fmt.Fprintf(w, `{"links":{"uaa":{"href":%q},"login":{"href":%q}}}`, "http://"+r.Host, "http://"+r.Host)
				case r.URL.Path == "/oauth/token":
					_, _ = fmt.Fprint(w, `{"access_token":"test-token","token_type":"bearer","expires_in":3600}`)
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
					_, _ = fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"ACTIVE","reason":"DEPLOYING","details":{"last_successful_healthcheck":"2026-01-01T00:00:00Z"}}}`)
				case r.Method == http.MethodGet && r.URL.Path == "/v3/deployments/deployment-1":
					switch tt.mode {
					case "stalled poll":
						<-r.Context().Done()
					case "poll error":
						http.Error(w, "poll failed", http.StatusInternalServerError)
					case "deployed":
						_, _ = fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"FINALIZED","reason":"DEPLOYED"}}`)
					case "canceled", "superseded":
						_, _ = fmt.Fprintf(w, `{"guid":"deployment-1","status":{"value":"FINALIZED","reason":%q}}`, strings.ToUpper(tt.mode))
					case "progress":
						if time.Since(start) >= timeout+timeout/4 {
							_, _ = fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"FINALIZED","reason":"DEPLOYED"}}`)
						} else if time.Since(start) >= timeout/2 {
							_, _ = fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"ACTIVE","reason":"DEPLOYING","details":{"last_successful_healthcheck":"2026-01-01T00:00:01Z"}}}`)
						} else {
							_, _ = fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"ACTIVE","reason":"DEPLOYING","details":{"last_successful_healthcheck":"2026-01-01T00:00:00Z"}}}`)
						}
					default:
						_, _ = fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"ACTIVE","reason":"DEPLOYING","details":{"last_successful_healthcheck":"2026-01-01T00:00:00Z"}}}`)
					}
				case r.Method == http.MethodPost && r.URL.Path == "/v3/deployments/deployment-1/actions/cancel":
					canceled.Store(true)
					if tt.mode == "cancel error" {
						http.Error(w, "cancel failed", http.StatusInternalServerError)
					} else {
						_, _ = fmt.Fprint(w, `{}`)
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
					_, _ = fmt.Fprintf(w, `{"links":{"uaa":{"href":%q},"login":{"href":%q}}}`, "http://"+r.Host, "http://"+r.Host)
				case r.URL.Path == "/oauth/token":
					_, _ = fmt.Fprint(w, `{"access_token":"test-token","token_type":"bearer","expires_in":3600}`)
				case r.Method == http.MethodGet && r.URL.Path == "/v3/apps/app-1/packages":
					_, _ = fmt.Fprint(w, `{"resources":[{"guid":"package-1","type":"bits","data":{}}]}`)
				case r.Method == http.MethodPost && r.URL.Path == "/v3/builds":
					_, _ = fmt.Fprint(w, `{"guid":"build-1"}`)
				case r.Method == http.MethodGet && r.URL.Path == "/v3/builds/build-1":
					_, _ = fmt.Fprint(w, `{"guid":"build-1","state":"STAGED","droplet":{"guid":"new-droplet"}}`)
				case r.Method == http.MethodPatch && r.URL.Path == "/v3/apps/app-1/relationships/current_droplet":
					associated.Store(true)
					_, _ = fmt.Fprint(w, `{"data":{"guid":"new-droplet"}}`)
				case r.Method == http.MethodPost && r.URL.Path == "/v3/deployments":
					deployed.Store(true)
					var create resource.DeploymentCreate
					if err := json.NewDecoder(r.Body).Decode(&create); err != nil || create.Droplet == nil || create.Droplet.GUID != "new-droplet" {
						t.Errorf("unexpected deployment droplet: %+v, error: %v", create.Droplet, err)
					}
					_, _ = fmt.Fprint(w, `{"guid":"deployment-1","status":{"value":"FINALIZED","reason":"DEPLOYED"}}`)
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
			err = restageApp(context.Background(), cfClient, &resource.App{Resource: resource.Resource{GUID: "app-1"}, Name: "app", State: tt.state}, "org", "space", "old-droplet", "", "", tt.restart, time.Second)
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
			_, _ = fmt.Fprintf(w, `{"links":{"uaa":{"href":%q},"login":{"href":%q}}}`, "http://"+r.Host, "http://"+r.Host)
			return
		case "/oauth/token":
			_, _ = fmt.Fprint(w, `{"access_token":"test-token","token_type":"bearer","expires_in":3600}`)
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
		_, _ = fmt.Fprint(w, want.response)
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
