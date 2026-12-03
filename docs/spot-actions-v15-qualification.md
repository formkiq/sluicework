# Actions v15 reported Spot qualification

The receiving tester reported a successful native Linux AMD64 Spot smoke at
[`ba2fa07`](https://github.com/formkiq/sluicework/commit/ba2fa074d18d74370e8ff64c80efc90a555701a4).
The retry used the same dispatcher, reviewed Actions v15 AMI and fixture as the
first attempt. This note records the supplied report; the private trial and its
telemetry were not independently rerun or retrieved here.

| Check | Reported result |
| --- | --- |
| Native Spot execution | AMD64 worker ran the smoke workflow |
| Docker actions | Dockerfile-based and digest-pinned image actions passed |
| Post steps | All three post steps passed |
| Artifact handoff | A separate workflow authenticated the artifact and executed its binary in a fresh pinned runtime |
| Final failure record | Private CloudWatch retained the complete v2 finished `run_container_step` record with exit code 7 after termination |
| Final cleanup record | The same private group retained the complete v2 finished `cleanup_job` record after termination |
| Restoration and cleanup | Trial settings were restored; both trial workers, their root volumes and runner registrations were removed |

The reported retry satisfies the outstanding **same-run final-record retention
and cleanup gate**. Full hook records, rather than delivery reports or snapshot
counts, were retained. A documentation-only update does not change the tested
runtime or the Actions v15 asset hashes.

## Unexplained first-attempt interruption

The first attempt received SIGTERM during the Dockerfile action and shut down.
Its private log retained an exit-143 record. The source of the signal remains
unknown. The successful retry does not establish a cause, and this is not evidence
of a deliberately exercised cancellation or AWS Spot-interruption scenario.

## Qualification limits and release checks

This result covers the reported native AMD64 smoke path. Keep separate coverage
for service-health failures, explicit cancellation/Spot interruption, expired
grants, partial rejection and network failures. Portable policy tests are not
substitutes for live failure-mode qualification. ARM64 Docker, emulation and
remote builders remain unqualified. The profile stays experimental and delivery
stays administrator-controlled and disabled by default.

CI remains a separate release requirement. At the tested revision, AMD64 and
public-source CI passed; ARM64 CI failed during fixture dependency installation
when Ubuntu Ports returned HTTP 404, before the identity-policy test ran. Require
fresh green checks before declaring the PR ready. Do not infer a runtime defect
or a resolved CI failure from the live smoke alone.

Private run identifiers, log destinations, account/AMI IDs, grants and telemetry
are intentionally omitted. Follow the [delivery design and repeatable merge
gate](hook-delivery-proposal.md#receiving-organization-merge-gate) for subsequent
runtime revisions.
