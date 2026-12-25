# How to Contribute

Kubermatic projects are [Apache 2.0 licensed](LICENSE) and accept contributions via
GitHub pull requests. This document outlines some of the conventions on
development workflow, commit message formatting, contact points and other
resources to make it easier to get your contribution accepted.

## Certificate of Origin

By contributing to this project you agree to the Developer Certificate of
Origin (DCO). This document was created by the Linux Kernel community and is a
simple statement that you, as a contributor, have the legal right to make the
contribution. See the [DCO](DCO) file for details.

Any copyright notices in this repo should specify the authors as "the  Kubermatic Kubernetes Platform contributors".

To sign your work, just add a line like this at the end of your commit message:

```
Signed-off-by: Joe Example <joe@example.com>
```

This can easily be done with the `--signoff` option to `git commit`.

Note that we're requiring all commits in a PR to be signed-off. If you already created a PR, you can sign-off all existing commits by rebasing with the `--signoff` flag.

```
git rebase --signoff origin/main
```

By doing this you state that you can certify the following (from <https://developercertificate.org/>):

```
Developer Certificate of Origin
Version 1.1

Copyright (C) 2004, 2006 The Linux Foundation and its contributors.

Everyone is permitted to copy and distribute verbatim copies of this
license document, but changing it is not allowed.


Developer's Certificate of Origin 1.1

By making a contribution to this project, I certify that:

(a) The contribution was created in whole or in part by me and I
    have the right to submit it under the open source license
    indicated in the file; or

(b) The contribution is based upon previous work that, to the best
    of my knowledge, is covered under an appropriate open source
    license and I have the right under that license to submit that
    work with modifications, whether created in whole or in part
    by me, under the same open source license (unless I am
    permitted to submit under a different license), as indicated
    in the file; or

(c) The contribution was provided directly to me by some other
    person who certified (a), (b) or (c) and I have not modified
    it.

(d) I understand and agree that this project and the contribution
    are public and that a record of the contribution (including all
    personal information I submit with it, including my sign-off) is
    maintained indefinitely and may be redistributed consistent with
    this project or the open source license(s) involved.
```

## Email and Chat

Kubermatic Kubernetes Platform currently uses the general Kubermatic email list and Slack channel:

- Email: [kubermatic-dev](https://groups.google.com/forum/#!forum/kubermatic-dev)
- Slack: #[Slack](https://join.slack.com/t/kubermatic-community/shared_invite/zt-vqjjqnza-dDw8BuUm3HvD4VGrVQ_ptw%20) on Slack

Please avoid emailing maintainers found in the MAINTAINERS file directly. They
are very busy and read the mailing lists.

## Reporting a security vulnerability

Due to their public nature, GitHub and mailing lists are not appropriate places for reporting vulnerabilities. If you suspect you have found a security vulnerability, please do not file a GitHub issue, but instead email security@kubermatic.com with the full details, including steps to reproduce the issue.

## Issues Before Pull Requests

Pull requests that arrive without any prior discussion cost the maintainers
more time than the change is worth, and are usually closed. Follow this
process for every non-trivial change:

- Open an issue first. Describe the problem, how you plan to solve it, and why.
- Wait for a maintainer to confirm the issue before you start working on a
  pull request. An open issue alone is not enough, a maintainer must have
  responded that the change is wanted.
- Link the confirmed issue in your pull request.

Trivial fixes (typos, broken links, small factual corrections in the
documentation) do not need an issue. If you are not sure whether your change
is trivial, open an issue and ask.

This applies to all contributions, including AI-assisted ones. AI assistance
is welcome, but the human submitting the pull request is responsible for the
change and must be able to explain and defend every part of it.

## Getting Started

- Fork the repository on GitHub
- Read the [README](README.md) for build and test instructions
- Play with the project, submit bugs, submit patches!

### Contribution Flow

This is a rough outline of what a contributor's workflow looks like:

- Open an issue describing the problem and your proposed change, and get a
  maintainer's confirmation before starting work (unless the change is
  trivial, see above).
- Create a topic branch from where you want to base your work (usually main).
- Make commits of logical units.
- Make sure your commit messages are in the proper format (see below).
- Push your changes to a topic branch in your fork of the repository.
- Make sure the tests pass, and add any new tests as appropriate.
- Submit a pull request to the original repository.

Thanks for your contributions!

## How to write a new e2e test

This applies to new tests only. Leave existing tests as they are.

This repository holds tests of KKP itself. Tests of the whole product, such as
an upgrade of KKP, belong in the `conformance-ee` repository. It can also import
the tests from this repository and run them against an installed KKP.

- Create a package `pkg/test/e2e/<name>` with a function
  `Run(ctx context.Context, t e2etest.T, env e2etest.Env)`. Put it in a file that
  does not end in `_test.go` and has no build tag, so that other repositories can
  import it. If more tests can use the same cluster, add more functions of this
  kind to the package instead of a new package.
- Split `Run` into steps with `e2etest.Step`. When a step fails, its name is in
  the failure message.
- Get everything that `Run` needs from `env`. Do not read flags or environment
  variables in `Run`, and do not create or delete the user cluster there.
- `Run` can run against a cluster that is used by others. Restore what you change
  with `t.Cleanup`, also when a step fails.
- In `<name>_test.go`, with the build tag `e2e`, create the cluster with the
  `jig` package and call `Run`. Delete that cluster with `t.Cleanup`, not with
  `defer`, so that it still exists when the cleanup of `Run` starts. Add the flag
  `-existing-cluster` to test a cluster that exists, and never delete that cluster.
- Add a script in `hack/ci` and a Prow job in `.prow`.

See `pkg/test/e2e/userclusterrbac` for an example. To run it against an existing
cluster:

```
KUBECONFIG=<seed kubeconfig> go test -count=1 -v -tags e2e ./pkg/test/e2e/userclusterrbac -existing-cluster <cluster ID>
```
