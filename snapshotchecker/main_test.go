package snapshotchecker

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
)

func TestCreateAlertInstanceStatus(t *testing.T) {
	oldOrgsSpaces, oldAlertMails := orgsSpaces, alertMails
	t.Cleanup(func() {
		orgsSpaces, alertMails = oldOrgsSpaces, oldAlertMails
	})

	tests := []struct {
		name       string
		status     *string
		wantAlerts int
	}{
		{name: "stopped", status: aws.String("stopped"), wantAlerts: 0},
		{name: "deleting", status: aws.String("deleting"), wantAlerts: 0},
		{name: "available", status: aws.String("available"), wantAlerts: 1},
		{name: "stopping", status: aws.String("stopping"), wantAlerts: 1},
		{name: "missing status", wantAlerts: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			space := SpaceConfig{}
			space.Metadata.Contact = "contact@example.com"
			orgsSpaces = map[string]SpaceConfig{"org/space": space}
			alertMails = nil
			createAlert(types.DBInstance{
				DBInstanceIdentifier: aws.String("instance"),
				DBInstanceStatus:     tt.status,
				TagList: []types.Tag{
					{Key: aws.String("OrganizationName"), Value: aws.String("org")},
					{Key: aws.String("SpaceName"), Value: aws.String("space")},
				},
			})
			if len(alertMails) != tt.wantAlerts {
				t.Fatalf("got %d alerts, want %d", len(alertMails), tt.wantAlerts)
			}
			if tt.wantAlerts != 0 && alertMails[0].To != "contact@example.com" {
				t.Errorf("alert recipient = %q, want contact@example.com", alertMails[0].To)
			}
		})
	}
}
