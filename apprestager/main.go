package apprestager

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudfoundry/go-cfclient/v3/client"
	"github.com/cloudfoundry/go-cfclient/v3/config"
	"github.com/cloudfoundry/go-cfclient/v3/resource"
	"github.com/rabobank/go-utils/apprestager/mail"
)

type appTarget struct {
	app                *resource.App
	orgName            string
	spaceName          string
	currentDropletGUID string
	buildpackName      string
	buildpackVersion   string
}

type buildpackVersionLookup struct {
	ctx      context.Context
	cfClient *client.Client
}

var buildpackFilenameVersion = regexp.MustCompile(`-v([0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.-]+)?)\.zip$`)

// Run executes apprestager.
func Run() {
	log.SetFlags(log.LstdFlags)
	log.SetOutput(os.Stderr)
	main()
}

func main() {
	cfAPIAddr := flag.String("cf-api-addr", "", "CF API URL (or CF_API_ADDR)")
	cfEnv := flag.String("cfenv", "", "CF environment name for failure emails (or CFENV)")
	cfUser := flag.String("cf-user", "", "CF user name (or CF_USER)")
	cfPassword := flag.String("cf-password", "", "CF password (prefer CF_PASSWORD)")
	buildpackName := flag.String("buildpack-name", "", "optional buildpack name to target")
	buildpackVersion := flag.String("buildpack-version", "", "optional buildpack version to target; use current for the installed version")
	orgNameFilter := flag.String("org", "", "optional org name to match")
	spaceNameFilter := flag.String("space", "", "optional space name to match")
	appNameFilter := flag.String("app", "", "optional app name to match")
	concurrency := flag.Int("concurrency", 4, "maximum number of restage goroutines to run in parallel")
	restart := flag.Bool("restart", false, "restart apps that were running before restaging")
	deploymentTimeout := flag.Duration("deploymentTimeout", 3*time.Minute, "maximum time without rolling deployment health progress (e.g. 3m)")
	spaceConfigLocation := flag.String("spaceConfigLocation", "", "space config directory for failure mail recipients")
	sendEmailsForFailures := flag.Bool("sendEmailsForFailures", true, "prepare failure mail JSON when a space config directory is configured")
	flag.Parse()

	if err := applyEnvDefaults(flag.CommandLine, os.LookupEnv); err != nil {
		log.Fatal(err)
	}
	if *concurrency < 1 {
		log.Fatalf("-concurrency must be at least 1, got %d", *concurrency)
	}
	if *deploymentTimeout <= 0 {
		log.Fatalf("-deploymentTimeout must be positive, got %s", *deploymentTimeout)
	}
	var notifications *mail.Notifications
	if *sendEmailsForFailures && strings.TrimSpace(*spaceConfigLocation) != "" {
		var err error
		notifications, err = mail.NewWithEnvironment(*spaceConfigLocation, *cfEnv)
		if err != nil {
			log.Fatalf("failed to configure failure emails: %v", err)
		}
	}
	ctx := context.Background()
	cfConfig, err := configFromCredentials(*cfAPIAddr, *cfUser, *cfPassword)
	if err != nil {
		log.Fatalf("failed to create CF config: %v", err)
	}
	cfClient, err := client.New(cfConfig)
	if err != nil {
		log.Fatalf("failed to create CF client: %v", err)
	}

	var installedVersions map[string]string
	currentVersionRequested := strings.EqualFold(strings.TrimSpace(*buildpackVersion), "current")
	if currentVersionRequested {
		versions, err := (buildpackVersionLookup{ctx: ctx, cfClient: cfClient}).currentBuildpackVersions()
		if err != nil {
			log.Fatalf("failed to resolve current buildpack versions: %v", err)
		}
		installedVersions = versions
		if strings.TrimSpace(*buildpackName) != "" {
			version, ok := versions[strings.ToLower(strings.TrimSpace(*buildpackName))]
			if !ok {
				log.Printf("warning: no unambiguous current version found for buildpack %q; matching apps will be restaged", *buildpackName)
				*buildpackVersion = ""
			} else {
				*buildpackVersion = version
				log.Printf("resolved current version of buildpack %q to %q", *buildpackName, version)
			}
		} else {
			log.Printf("resolved current buildpack versions: %v", versions)
		}
	}

	apps, spaces, orgs, err := listTargetApps(ctx, cfClient, *orgNameFilter, *spaceNameFilter, *appNameFilter)
	if err != nil {
		log.Fatalf("failed to list apps: %v", err)
	}

	orgNamesByGUID := map[string]string{}
	for _, org := range orgs {
		if org != nil {
			orgNamesByGUID[org.GUID] = org.Name
		}
	}
	spaceNamesByGUID := map[string]string{}
	spaceOrgByGUID := map[string]string{}
	for _, space := range spaces {
		if space == nil {
			continue
		}
		spaceNamesByGUID[space.GUID] = space.Name
		if space.Relationships != nil && space.Relationships.Organization != nil && space.Relationships.Organization.Data != nil {
			spaceOrgByGUID[space.GUID] = space.Relationships.Organization.Data.GUID
		}
	}

	candidates := make([]appTarget, 0)
	for _, app := range apps {
		if app == nil {
			continue
		}
		spaceGUID := ""
		if app.Relationships.Space.Data != nil {
			spaceGUID = app.Relationships.Space.Data.GUID
		}
		orgName := orgNamesByGUID[spaceOrgByGUID[spaceGUID]]
		spaceName := spaceNamesByGUID[spaceGUID]
		if !matchOptionalTarget(*orgNameFilter, *spaceNameFilter, *appNameFilter, orgName, spaceName, app.Name) {
			continue
		}

		if currentVersionRequested && strings.TrimSpace(*buildpackName) == "" {
			dropletGUID, name, version, found, err := outdatedCurrentBuildpack(ctx, cfClient, app, installedVersions)
			if err != nil {
				log.Printf("warning: unable to determine buildpack for %s/%s/%s: %v", orgName, spaceName, app.Name, err)
				continue
			}
			if !found {
				continue
			}
			candidates = append(candidates, appTarget{
				app: app, orgName: orgName, spaceName: spaceName, currentDropletGUID: dropletGUID,
				buildpackName: name, buildpackVersion: version,
			})
			continue
		}

		currentDropletGUID, _, currentBuildpackVersion, found, err := currentBuildpackVersion(ctx, cfClient, app, *buildpackName)
		if err != nil {
			log.Printf("warning: unable to determine buildpack for %s/%s/%s: %v", orgName, spaceName, app.Name, err)
			continue
		}
		if !found {
			log.Printf("skip %s/%s/%s: current droplet does not report buildpack %q", orgName, spaceName, app.Name, *buildpackName)
			continue
		}
		if strings.TrimSpace(*buildpackVersion) != "" &&
			strings.TrimSpace(currentBuildpackVersion) == strings.TrimSpace(*buildpackVersion) {
			log.Printf("skip %s/%s/%s: buildpack %q is already version %q", orgName, spaceName, app.Name, *buildpackName, *buildpackVersion)
			continue
		}
		candidates = append(candidates, appTarget{
			app:                app,
			orgName:            orgName,
			spaceName:          spaceName,
			currentDropletGUID: currentDropletGUID,
			buildpackName:      *buildpackName,
			buildpackVersion:   *buildpackVersion,
		})
	}

	if len(candidates) == 0 {
		log.Printf("no apps matched buildpack %q and need a restage to reach version %q", *buildpackName, *buildpackVersion)
		return
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].orgName == candidates[j].orgName {
			if candidates[i].spaceName == candidates[j].spaceName {
				return candidates[i].app.Name < candidates[j].app.Name
			}
			return candidates[i].spaceName < candidates[j].spaceName
		}
		return candidates[i].orgName < candidates[j].orgName
	})

	log.Printf("restaging %d apps matching buildpack %q and needing version %q with concurrency=%d", len(candidates), *buildpackName, *buildpackVersion, *concurrency)

	jobs := make(chan appTarget)
	var wg sync.WaitGroup
	var successfulRestages int
	var successfulRestagesMu sync.Mutex
	var failedRestages atomic.Int32
	for i := 0; i < *concurrency; i++ {
		wg.Go(func() {
			for job := range jobs {
				if err := restageApp(ctx, cfClient, job.app, job.orgName, job.spaceName, job.currentDropletGUID, job.buildpackName, job.buildpackVersion, *restart, *deploymentTimeout); err != nil {
					failedRestages.Add(1)
					log.Printf("failed restage %s/%s/%s: %v", job.orgName, job.spaceName, job.app.Name, err)
					if notifications != nil {
						if mailErr := notifications.AddFailure(job.orgName, job.spaceName, job.app.Name, err); mailErr != nil {
							log.Printf("failed to prepare failure email for %s/%s/%s: %v", job.orgName, job.spaceName, job.app.Name, mailErr)
						}
					}
					continue
				}
				successfulRestagesMu.Lock()
				successfulRestages++
				log.Printf("%d - completed restage %s/%s/%s", successfulRestages, job.orgName, job.spaceName, job.app.Name)
				successfulRestagesMu.Unlock()
			}
		})
	}

	for _, candidate := range candidates {
		//log.Printf("queued %s/%s/%s for restage", candidate.orgName, candidate.spaceName, candidate.app.Name)
		jobs <- candidate
	}
	close(jobs)
	wg.Wait()

	log.Printf("completed restage scan for buildpack %q version %q: %d restages performed, %d restages failed", *buildpackName, *buildpackVersion, successfulRestages, failedRestages.Load())
	if notifications != nil {
		if err := notifications.Write(os.Stdout); err != nil {
			log.Fatalf("failed to output failure emails: %v", err)
		}
	}
}

func applyEnvDefaults(flags *flag.FlagSet, lookupEnv func(string) (string, bool)) error {
	explicit := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	for _, setting := range []struct {
		flagName string
		envName  string
	}{
		{"cf-api-addr", "CF_API_ADDR"},
		{"cfenv", "CFENV"},
		{"cf-user", "CF_USER"},
		{"cf-password", "CF_PASSWORD"},
		{"buildpack-name", "BUILDPACK_NAME"},
		{"buildpack-version", "BUILDPACK_VERSION"},
		{"org", "ORG"},
		{"space", "SPACE"},
		{"app", "APP"},
		{"concurrency", "CONCURRENCY"},
		{"restart", "RESTART"},
		{"deploymentTimeout", "DEPLOYMENT_TIMEOUT"},
		{"spaceConfigLocation", "SPACE_CONFIG_LOCATION"},
		{"sendEmailsForFailures", "SEND_EMAILS_FOR_FAILURES"},
	} {
		if explicit[setting.flagName] {
			continue
		}
		if value, ok := lookupEnv(setting.envName); ok {
			if err := flags.Set(setting.flagName, value); err != nil {
				return fmt.Errorf("invalid %s: %w", setting.envName, err)
			}
		}
	}
	return nil
}

func (lookup buildpackVersionLookup) currentBuildpackVersions() (map[string]string, error) {
	buildpacks, err := lookup.cfClient.Buildpacks.ListAll(lookup.ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("list buildpacks: %w", err)
	}
	versions := make(map[string]string, len(buildpacks))
	ambiguous := make(map[string]bool)
	for _, buildpack := range buildpacks {
		if buildpack == nil || strings.TrimSpace(buildpack.Name) == "" {
			log.Printf("warning: ignoring buildpack with no name")
			continue
		}
		name := strings.ToLower(strings.TrimSpace(buildpack.Name))
		if ambiguous[name] {
			continue
		}
		var matches []string
		if buildpack.Filename != nil {
			matches = buildpackFilenameVersion.FindStringSubmatch(*buildpack.Filename)
		}
		if len(matches) != 2 {
			log.Printf("warning: cannot determine version from filename for buildpack %q", buildpack.Name)
			delete(versions, name)
			ambiguous[name] = true
			continue
		}
		if existing, ok := versions[name]; ok && existing != matches[1] {
			log.Printf("warning: buildpack %q has conflicting installed versions %q and %q", buildpack.Name, existing, matches[1])
			delete(versions, name)
			ambiguous[name] = true
			continue
		}
		versions[name] = matches[1]
	}
	return versions, nil
}

func listTargetApps(ctx context.Context, cfClient *client.Client, orgFilter, spaceFilter, appFilter string) ([]*resource.App, []*resource.Space, []*resource.Organization, error) {
	opts := client.NewAppListOptions()
	if strings.TrimSpace(appFilter) != "" {
		opts.Names.EqualTo(appFilter)
	}
	if strings.TrimSpace(orgFilter) != "" {
		orgOpts := client.NewOrganizationListOptions()
		orgOpts.Names.EqualTo(orgFilter)
		orgs, err := cfClient.Organizations.ListAll(ctx, orgOpts)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("resolve org %q: %w", orgFilter, err)
		}
		if len(orgs) == 0 {
			return nil, nil, nil, nil
		}
		orgGUIDs := make([]string, 0, len(orgs))
		for _, org := range orgs {
			orgGUIDs = append(orgGUIDs, org.GUID)
		}
		opts.OrganizationGUIDs.EqualTo(orgGUIDs...)
	}
	if strings.TrimSpace(spaceFilter) != "" {
		spaceOpts := client.NewSpaceListOptions()
		spaceOpts.Names.EqualTo(spaceFilter)
		spaceOpts.OrganizationGUIDs = opts.OrganizationGUIDs
		spaces, err := cfClient.Spaces.ListAll(ctx, spaceOpts)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("resolve space %q: %w", spaceFilter, err)
		}
		if len(spaces) == 0 {
			return nil, nil, nil, nil
		}
		spaceGUIDs := make([]string, 0, len(spaces))
		for _, space := range spaces {
			spaceGUIDs = append(spaceGUIDs, space.GUID)
		}
		opts.SpaceGUIDs.EqualTo(spaceGUIDs...)
	}
	return cfClient.Applications.ListIncludeSpacesAndOrganizationsAll(ctx, opts)
}

func matchOptionalTarget(orgFilter, spaceFilter, appFilter, orgName, spaceName, appName string) bool {
	if strings.TrimSpace(orgFilter) != "" && !strings.EqualFold(orgName, orgFilter) {
		return false
	}
	if strings.TrimSpace(spaceFilter) != "" && !strings.EqualFold(spaceName, spaceFilter) {
		return false
	}
	if strings.TrimSpace(appFilter) != "" && !strings.EqualFold(appName, appFilter) {
		return false
	}
	return true
}

func configFromCredentials(apiAddress, username, password string) (*config.Config, error) {
	apiAddress = strings.TrimSpace(apiAddress)
	if apiAddress == "" {
		return nil, errors.New("-cf-api-addr or CF_API_ADDR is required")
	}
	if strings.TrimSpace(username) == "" {
		return nil, errors.New("-cf-user or CF_USER is required")
	}
	if strings.TrimSpace(password) == "" {
		return nil, errors.New("-cf-password or CF_PASSWORD is required")
	}
	return config.New(apiAddress, config.UserPassword(username, password))
}

func currentBuildpackVersion(ctx context.Context, cfClient *client.Client, app *resource.App, buildpackName string) (string, string, string, bool, error) {
	droplet, err := currentDropletForApp(ctx, cfClient, app)
	if err != nil {
		return "", "", "", false, err
	}
	if droplet == nil {
		return "", "", "", false, nil
	}
	for _, bp := range droplet.Buildpacks {
		name := strings.TrimSpace(bp.Name)
		buildpackReported := strings.TrimSpace(bp.BuildpackName)
		if name == "" {
			name = buildpackReported
		}
		if buildpackReported == "" {
			buildpackReported = name
		}
		if strings.TrimSpace(buildpackName) == "" ||
			strings.EqualFold(name, buildpackName) ||
			strings.EqualFold(buildpackReported, buildpackName) {
			return droplet.GUID, name, bp.Version, true, nil
		}
	}
	return droplet.GUID, "", "", false, nil
}

func currentDropletForApp(ctx context.Context, cfClient *client.Client, app *resource.App) (*resource.Droplet, error) {
	droplet, err := cfClient.Droplets.GetCurrentForApp(ctx, app.GUID)
	if err != nil {
		if strings.Contains(err.Error(), "404") || strings.Contains(strings.ToLower(err.Error()), "not found") {
			return nil, nil
		}
		return nil, fmt.Errorf("get current droplet for app %s: %w", app.Name, err)
	}
	return droplet, nil
}

func outdatedCurrentBuildpack(ctx context.Context, cfClient *client.Client, app *resource.App, versions map[string]string) (string, string, string, bool, error) {
	droplet, err := currentDropletForApp(ctx, cfClient, app)
	if err != nil {
		return "", "", "", false, err
	}
	if droplet == nil {
		return "", "", "", false, nil
	}
	var outdatedName, desiredVersion string
	found := false
	for _, buildpack := range droplet.Buildpacks {
		name := strings.TrimSpace(buildpack.Name)
		if name == "" {
			name = strings.TrimSpace(buildpack.BuildpackName)
		}
		version, ok := versions[strings.ToLower(name)]
		if !ok || strings.TrimSpace(version) == "" {
			log.Printf("warning: app %s buildpack %q has no unambiguous installed version; selecting for restage", app.Name, name)
		}
		if !found && (!ok || strings.TrimSpace(version) == "" || strings.TrimSpace(buildpack.Version) != version) {
			outdatedName, desiredVersion = name, version
			found = true
		}
	}
	return droplet.GUID, outdatedName, desiredVersion, found, nil
}

func restageApp(ctx context.Context, cfClient *client.Client, app *resource.App, orgName, spaceName, currentDropletGUID, buildpackName, buildpackVersion string, restart bool, deploymentTimeout time.Duration) error {
	log.Printf("restaging %s/%s/%s current-droplet-guid=%s buildpack=%s desired-version=%s", orgName, spaceName, app.Name, currentDropletGUID, buildpackName, buildpackVersion)

	readyPackageOpts := client.NewPackageListOptions()
	readyPackageOpts.States.EqualTo(string(resource.PackageStateReady))
	readyPackageOpts.OrderBy = "-created_at"
	pkgs, _, err := cfClient.Packages.ListForApp(ctx, app.GUID, readyPackageOpts)
	if err != nil {
		return fmt.Errorf("list READY packages for app %s: %w", app.Name, err)
	}
	if len(pkgs) == 0 {
		return fmt.Errorf("app %s has no READY package to restage from", app.Name)
	}
	newestPackage := pkgs[0]
	//log.Printf("selected READY package guid=%s for app=%s", newestPackage.GUID, app.Name)

	build, err := cfClient.Builds.Create(ctx, resource.NewBuildCreate(newestPackage.GUID))
	if err != nil {
		return fmt.Errorf("create build for app %s from package %s: %w", app.Name, newestPackage.GUID, err)
	}
	//log.Printf("created build guid=%s for app=%s", build.GUID, app.Name)

	pollOpts := client.NewPollingOptions()
	pollOpts.Timeout = 30 * time.Minute
	pollOpts.CheckInterval = 10 * time.Second
	if err := cfClient.Builds.PollStaged(ctx, build.GUID, pollOpts); err != nil {
		return fmt.Errorf("build %s for app %s did not stage successfully: %w", build.GUID, app.Name, err)
	}
	stagedBuild, err := cfClient.Builds.Get(ctx, build.GUID)
	if err != nil {
		return fmt.Errorf("get staged build %s for app %s: %w", build.GUID, app.Name, err)
	}
	if stagedBuild.Droplet == nil || stagedBuild.Droplet.GUID == "" {
		return fmt.Errorf("build %s for app %s has no resulting droplet", build.GUID, app.Name)
	}
	//log.Printf("staged build guid=%s produced droplet guid=%s for app=%s", stagedBuild.GUID, stagedBuild.Droplet.GUID, app.Name)

	if restart && (strings.EqualFold(app.State, "STARTED") || strings.EqualFold(app.State, "RUNNING")) {
		if err := rollingRestart(ctx, cfClient, app.GUID, stagedBuild.Droplet.GUID, deploymentTimeout); err != nil {
			return fmt.Errorf("rolling restart app %s failed after restaging: %w", app.Name, err)
		}
		log.Printf("restarted app=%s because it was in state %s before restaging", app.Name, app.State)
	} else if _, err := cfClient.Droplets.SetCurrentAssociationForApp(ctx, app.GUID, stagedBuild.Droplet.GUID); err != nil {
		return fmt.Errorf("set current droplet for app %s to %s: %w", app.Name, stagedBuild.Droplet.GUID, err)
	}
	return nil
}

func rollingRestart(ctx context.Context, cfClient *client.Client, appGUID, dropletGUID string, timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("deployment timeout must be positive, got %s", timeout)
	}
	maxInFlight := 1
	create := resource.NewDeploymentCreate(appGUID)
	create.Droplet = &resource.Relationship{GUID: dropletGUID}
	create.Strategy = "rolling"
	create.Options = &resource.DeploymentOptions{MaxInFlight: &maxInFlight}
	deployment, err := cfClient.Deployments.Create(ctx, create)
	if err != nil {
		return fmt.Errorf("create deployment: %w", err)
	}
	if deployment.GUID == "" {
		return errors.New("created deployment has no GUID")
	}
	deploymentGUID := deployment.GUID

	deadline := time.Now().Add(timeout)
	var lastHealthy *time.Time
	if deployment.Status.Details != nil {
		lastHealthy = deployment.Status.Details.LastSuccessfulHealthcheck
	}
	interval := max(time.Nanosecond, min(5*time.Second, timeout/4))
	for {
		if deployment.Status.Value == "FINALIZED" {
			if deployment.Status.Reason == "DEPLOYED" {
				return nil
			}
			return fmt.Errorf("deployment %s finalized with reason %s", deployment.GUID, deployment.Status.Reason)
		}
		if deployment.Status.Value != "ACTIVE" {
			return fmt.Errorf("deployment %s has unexpected status %q (reason %q)", deployment.GUID, deployment.Status.Value, deployment.Status.Reason)
		}
		wait := min(interval, time.Until(deadline))
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("wait for deployment %s: %w", deployment.GUID, ctx.Err())
			case <-timer.C:
			}
		}

		pollCtx, cancel := context.WithDeadline(ctx, deadline)
		deployment, err = cfClient.Deployments.Get(pollCtx, deploymentGUID)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("wait for deployment: %w", ctx.Err())
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("get deployment: %w", err)
			}
			if time.Until(deadline) > 0 {
				return fmt.Errorf("get deployment: %w", err)
			}
		} else {
			if deployment.Status.Value == "FINALIZED" {
				continue
			}
			if deployment.Status.Details != nil && deployment.Status.Details.LastSuccessfulHealthcheck != nil {
				healthy := deployment.Status.Details.LastSuccessfulHealthcheck
				if lastHealthy != nil && healthy.After(*lastHealthy) {
					deadline = time.Now().Add(timeout)
				}
				lastHealthy = healthy
			}
		}
		if time.Until(deadline) <= 0 {
			cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			cancelErr := cfClient.Deployments.Cancel(cancelCtx, deploymentGUID)
			cancel()
			if cancelErr != nil {
				return fmt.Errorf("deployment health progress timed out after %s; cancel deployment failed: %w", timeout, cancelErr)
			}
			return fmt.Errorf("deployment health progress timed out after %s; deployment cancellation requested", timeout)
		}
	}
}
