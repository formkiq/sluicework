#!/usr/bin/python3
"""Gate the one-job runner before any workflow steps receive execution."""
import json
import os
import platform
from pathlib import Path


def authorized(env, event, expected, host_system=None, host_machine=None):
    job = expected["job"]
    identity = {
        "GITHUB_REPOSITORY": job["repository"],
        "GITHUB_WORKFLOW_REF": job["workflowRef"],
        "GITHUB_SHA": job["workflowSha"],
        "GITHUB_EVENT_NAME": "workflow_dispatch",
    }
    selected = expected.get('platform', job.get('platform', job.get('policy', {}).get('platform') or 'linux-arm64'))
    if selected not in ('linux-arm64', 'linux-x64'):
        return False
    if job.get('platform', selected) != selected or (job.get('policy', {}).get('platform') or selected) != selected:
        return False
    if (host_system or platform.system()) != 'Linux' or (host_machine or platform.machine()) != {'linux-arm64':'aarch64', 'linux-x64':'x86_64'}[selected]:
        return False
    inputs = {
        "request_id": job["requestId"],
        "source_sha": job["sourceSha"],
        "build_kind": job["kind"],
        "host": "local",
        "local_platform": selected,
        "machine_label": expected["label"],
    }
    if job.get('artifactTarget'):
        inputs['artifact_target'] = job['artifactTarget']
    return all(env.get(k) == v for k, v in identity.items()) and all(
        event.get("inputs", {}).get(k) == v for k, v in inputs.items()
    )


if __name__ == "__main__":
    path = Path("/opt/sluicework-worker/expected-job.json")
    if not path.exists():
        path = Path("/opt/sluicework-runner/expected-job.json")
    expected = json.loads(path.read_text())
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    if not authorized(os.environ, event, expected):
        raise SystemExit("This Spot runner is reserved for a different build")
    if expected['job'].get('capability') == 'docker-shell-v1':
        if os.environ.get('DOCKER_HOST') != 'unix:///run/sluicework-docker/docker.sock':
            raise SystemExit('Unexpected Docker endpoint')
        import subprocess
        result = subprocess.run(['/usr/bin/docker', 'info', '--format', '{{json .}}'], capture_output=True, text=True, timeout=10, check=True)
        info = json.loads(result.stdout)
        if os.environ.get('DOCKER_HOST') != 'unix:///run/sluicework-docker/docker.sock' or not any('rootless' in value for value in info.get('SecurityOptions', [])) or info.get('Architecture') not in ('x86_64', 'amd64') or info.get('ServerVersion') != '29.10.1':
            raise SystemExit('Docker runner is unhealthy before workflow steps')
