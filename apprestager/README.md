# apprestager

Run `go run . -help` for the available filters and options. By default, restaging
updates the app's current droplet without restarting it. Use `-restart` to
roll out the new droplet to apps that were running before restaging.

Use `-buildpack-version current` to retrieve the installed versions of all CF
buildpacks and compare them with each app's current droplet. An app is selected
if any of its identifiable buildpacks differs from its installed version.
Optionally use `-buildpack-name java_buildpack` to restrict the comparison to
one buildpack. Versions are extracted from installed buildpack filenames, for
example `java_buildpack-cflinuxfs5-v5.1.4.zip` yields `5.1.4`.

The tool warns when an installed version is missing or ambiguous (including
conflicting versions across stacks) and cannot compare that buildpack. If a
specific buildpack was requested, an unresolved version stops the scan. This
uses installed versions, not a check for newer upstream releases.

Rolling deployments use `max_in_flight=1`. The `-deploymentTimeout` duration
defaults to `3m` and limits the time without deployment health progress, not the
total rollout time. If the timeout expires, apprestager requests cancellation
of the deployment and reports an error.
