package serviceusage

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cloudfoundry/go-cfclient/v3/client"
	"github.com/cloudfoundry/go-cfclient/v3/config"
	"github.com/cloudfoundry/go-cfclient/v3/resource"
)

var (
	apiAddress          = os.Getenv("CF_API_ADDR")
	cfUsername          = os.Getenv("CF_USERNAME")
	cfPassword          = os.Getenv("CF_PASSWORD")
	serviceOfferingsStr = os.Getenv("SERVICE_OFFERINGS")
	serviceOfferings    []string
	cfConfig            *config.Config
	ctx                 = context.Background()
	cfClient            *client.Client
	cfClientMu          sync.Mutex
	offeringNamesByGuid = make(map[string]string)
	orgCacheByGuid      = make(map[string]*resource.Organization)
	spaceCacheByGuid    = make(map[string]*resource.Space)
)

func environmentComplete(diagnostics io.Writer) bool {
	envComplete := true
	if apiAddress == "" {
		_, _ = fmt.Fprintln(diagnostics, "missing envvar : CF_API_ADDR")
		envComplete = false
	}
	if cfUsername == "" {
		_, _ = fmt.Fprintln(diagnostics, "missing envvar : CF_USERNAME")
		envComplete = false
	}
	if cfPassword == "" {
		_, _ = fmt.Fprintln(diagnostics, "missing envvar : CF_PASSWORD")
		envComplete = false
	}

	if serviceOfferingsStr == "" {
		_, _ = fmt.Fprintln(diagnostics, "missing envvar : SERVICE_OFFERINGS")
		envComplete = false
	} else {
		for serviceOffering := range strings.SplitSeq(serviceOfferingsStr, ",") {
			trimmed := strings.TrimSpace(serviceOffering)
			if trimmed != "" {
				serviceOfferings = append(serviceOfferings, trimmed)
			}
		}
		if len(serviceOfferings) == 0 {
			_, _ = fmt.Fprintln(diagnostics, "missing envvar : SERVICE_OFFERINGS (no valid offerings after parsing)")
			envComplete = false
		}
	}

	if envComplete {
		_, _ = fmt.Fprintln(diagnostics, "Running with the following options:")
		_, _ = fmt.Fprintf(diagnostics, " CF_API_ADDR: %s\n", apiAddress)
		_, _ = fmt.Fprintf(diagnostics, " CF_USERNAME: %s\n", cfUsername)
		_, _ = fmt.Fprintf(diagnostics, " SERVICE_OFFERINGS: %s\n\n", serviceOfferings)
		getCFClient()
	}

	return envComplete
}

func getCFClient() {
	var err error
	if cfConfig, err = config.New(apiAddress, config.ClientCredentials(cfUsername, cfPassword), config.SkipTLSValidation()); err != nil {
		log.Fatalf("failed to create new config: %s", err)
	}
	if cfClient, err = client.New(cfConfig); err != nil {
		log.Fatalf("failed to create new client: %s", err)
	}
	// refresh the client every 90 minutes to get a new refresh token
	go func() {
		ticker := time.NewTicker(90 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			newClient, err := client.New(cfConfig)
			if err != nil {
				log.Printf("failed to refresh cfclient, error is %s", err)
			} else {
				cfClientMu.Lock()
				cfClient = newClient
				cfClientMu.Unlock()
			}
		}
	}()
	return
}

type outputRow struct {
	OfferingName    string `json:"offering_name"`
	ServiceInstance string `json:"service_instance"`
	UpdatedAt       string `json:"updated_at"`
	LastOperation   string `json:"last_operation"`
	OrgName         string `json:"org"`
	SpaceName       string `json:"space"`
	AppName         string `json:"bound_app"`
}

// Run executes serviceusage.
func Run() {
	jsonOutput := flag.Bool("json", false, "write service usage records as a JSON array")
	flag.Parse()
	diagnostics := os.Stdout
	if *jsonOutput {
		diagnostics = os.Stderr
	}
	if !environmentComplete(diagnostics) {
		os.Exit(8)
	}
	servicePlanListOptions := client.ServicePlanListOptions{ListOptions: &client.ListOptions{}, ServiceOfferingNames: client.Filter{Values: serviceOfferings}}
	if servicePlans, err := cfClient.ServicePlans.ListAll(ctx, &servicePlanListOptions); err != nil {
		log.Fatalf("failed to list service plans: %s", err)
	} else {
		var rows []outputRow

		for _, servicePlan := range servicePlans {
			serviceInstanceListOptions := client.ServiceInstanceListOptions{
				ListOptions:      &client.ListOptions{PerPage: 4999},
				ServicePlanGUIDs: client.Filter{Values: []string{servicePlan.GUID}},
			}
			if serviceInstances, err := cfClient.ServiceInstances.ListAll(ctx, &serviceInstanceListOptions); err != nil {
				log.Printf("failed to list service instances: %s", err)
			} else {
				for _, serviceInstance := range serviceInstances {
					if serviceBindings, err := cfClient.ServiceCredentialBindings.ListAll(ctx, &client.ServiceCredentialBindingListOptions{ListOptions: &client.ListOptions{}, ServiceInstanceGUIDs: client.Filter{Values: []string{serviceInstance.GUID}}}); err != nil {
						log.Printf("failed to list service bindings for service instance guid %s: %s", serviceInstance.GUID, err)
					} else {
						for _, serviceBinding := range serviceBindings {
							// Skip bindings that are not app bindings (e.g. service keys)
							if serviceBinding.Relationships.App == nil || serviceBinding.Relationships.App.Data == nil {
								continue
							}
							if app, err := cfClient.Applications.Get(ctx, serviceBinding.Relationships.App.Data.GUID); err != nil {
								log.Printf("failed to get app for guid %s: %s", serviceBinding.Relationships.App.Data.GUID, err)
							} else {
								if app.State == "STARTED" {
									if space, err := getSpaceByGuidCached(serviceInstance.Relationships.Space.Data.GUID); err != nil {
										log.Printf("failed to get space for guid %s: %s", serviceInstance.Relationships.Space.Data.GUID, err)
									} else {
										if org, err := getOrgByGuidCached(space.Relationships.Organization.Data.GUID); err != nil {
											log.Printf("failed to get org for guid %s: %s", space.Relationships.Organization.Data.GUID, err)
										} else {
											rows = append(rows, outputRow{
												OfferingName:    offeringNameByGuid(servicePlan.Relationships.ServiceOffering.Data.GUID),
												ServiceInstance: serviceInstance.Name,
												UpdatedAt:       serviceInstance.UpdatedAt.Format(time.RFC3339),
												LastOperation:   serviceInstance.LastOperation.UpdatedAt.Format(time.RFC3339),
												OrgName:         org.Name,
												SpaceName:       space.Name,
												AppName:         app.Name,
											})
										}
									}
								}
							}
						}
					}
				}
			}
		}

		// Sort by org, then space, then app
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].OrgName != rows[j].OrgName {
				return rows[i].OrgName < rows[j].OrgName
			}
			if rows[i].SpaceName != rows[j].SpaceName {
				return rows[i].SpaceName < rows[j].SpaceName
			}
			return rows[i].AppName < rows[j].AppName
		})

		if err := writeOutput(os.Stdout, rows, *jsonOutput); err != nil {
			log.Fatalf("failed to write service usage: %s", err)
		}
	}
}

func writeOutput(w io.Writer, rows []outputRow, jsonOutput bool) error {
	if jsonOutput {
		if rows == nil {
			rows = []outputRow{}
		}
		return json.NewEncoder(w).Encode(rows)
	}
	const format = "%-15s %-60s %-20s %-20s %-30s %-40s %-40s\n"
	if _, err := fmt.Fprintf(w, format, "Offering name", "Service Instance", "Updated At", "Last operation", "Org", "Space", "Bound App"); err != nil {
		return err
	}
	for _, row := range rows {
		if _, err := fmt.Fprintf(w, format, row.OfferingName, row.ServiceInstance, row.UpdatedAt, row.LastOperation, row.OrgName, row.SpaceName, row.AppName); err != nil {
			return err
		}
	}
	return nil
}

func offeringNameByGuid(offeringGuid string) string {
	if offeringNamesByGuid[offeringGuid] != "" {
		return offeringNamesByGuid[offeringGuid]
	}
	if offering, err := cfClient.ServiceOfferings.Get(ctx, offeringGuid); err != nil {
		log.Printf("failed to get service offering for guid %s: %s", offeringGuid, err)
		return ""
	} else {
		offeringNamesByGuid[offeringGuid] = offering.Name
	}
	return offeringNamesByGuid[offeringGuid]
}

func getOrgByGuidCached(orgGuid string) (org *resource.Organization, err error) {
	inCache := false
	if org, inCache = orgCacheByGuid[orgGuid]; inCache {
		return org, err
	}
	if org, err = cfClient.Organizations.Get(ctx, orgGuid); err != nil {
		return nil, err
	}

	orgCacheByGuid[orgGuid] = org
	return org, err
}

func getSpaceByGuidCached(spaceGuid string) (space *resource.Space, err error) {
	inCache := false
	if space, inCache = spaceCacheByGuid[spaceGuid]; inCache {
		return space, err
	}
	if space, err = cfClient.Spaces.Get(ctx, spaceGuid); err != nil {
		return nil, err
	}

	spaceCacheByGuid[spaceGuid] = space
	return space, err
}
