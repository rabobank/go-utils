module github.com/rabobank/go-utils/uaausercleaner

go 1.27

replace (
	golang.org/x/net => golang.org/x/net v0.65.0
	golang.org/x/text => golang.org/x/text v0.45.0
)

require github.com/cloudfoundry-community/go-uaa v0.5.4

require (
	github.com/pkg/errors v0.9.1 // indirect
	golang.org/x/oauth2 v0.38.0 // indirect
)
