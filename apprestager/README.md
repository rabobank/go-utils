# apprestager

Run `go run . -help` for the available filters and options. By default, restaging
updates the app's current droplet without restarting it. Use `-restart` to
roll out the new droplet to apps that were running before restaging.

Set `CF_API_ADDR` to the Cloud Foundry API URL, `CF_USER` to the user name,
and `CF_PASSWORD` to the password, or use the corresponding flags below.
Apprestager authenticates with the CF user password grant and verifies TLS
certificates. It does not read CF CLI credentials or the target from `CF_HOME`.
Prefer `CF_PASSWORD` over `-cf-password`: command-line arguments can be exposed
in process listings and shell history.

Every option can also be supplied through an environment variable:

| Flag | Environment variable | Default |
| --- | --- | --- |
| `-cf-api-addr` | `CF_API_ADDR` | required |
| `-cf-user` | `CF_USER` | required |
| `-cf-password` | `CF_PASSWORD` | required |
| `-buildpack-name` | `APPRESTAGER_BUILDPACK_NAME` | empty |
| `-buildpack-version` | `APPRESTAGER_BUILDPACK_VERSION` | empty |
| `-org` | `APPRESTAGER_ORG` | empty |
| `-space` | `APPRESTAGER_SPACE` | empty |
| `-app` | `APPRESTAGER_APP` | empty |
| `-concurrency` | `APPRESTAGER_CONCURRENCY` | `4` |
| `-restart` | `APPRESTAGER_RESTART` | `false` |
| `-deploymentTimeout` | `APPRESTAGER_DEPLOYMENT_TIMEOUT` | `3m` |

Explicit flags override their corresponding environment variables. Boolean
values use Go's standard flag syntax, and durations use units such as `3m` or
`30s`. Invalid environment values cause an error unless the corresponding flag
is explicitly set.

Use `-buildpack-version current` to retrieve the installed versions of all CF
buildpacks and compare them with each app's current droplet. An app is selected
if any of its buildpacks differs from its installed version or either version
cannot be determined.
Optionally use `-buildpack-name java_buildpack` to restrict the comparison to
one buildpack. Versions are extracted from installed buildpack filenames, for
example `java_buildpack-cflinuxfs5-v5.1.4.zip` yields `5.1.4`.

The tool warns when an installed version is missing or ambiguous (including
conflicting versions across stacks) and selects matching apps for restaging.
When a specific buildpack is requested, apps must still report that buildpack.
This uses installed versions, not a check for newer upstream releases. Errors
retrieving buildpack or droplet information are reported rather than treated as
unknown versions.

Rolling deployments use `max_in_flight=1`. The `-deploymentTimeout` duration
defaults to `3m` and limits the time without deployment health progress, not the
total rollout time. If the timeout expires, apprestager requests cancellation
of the deployment and reports an error.
