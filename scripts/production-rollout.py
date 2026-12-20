#!/usr/bin/env python3
"""Deploy verified main artifacts serially, with host preflight and observation."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys


ROOT = Path(__file__).resolve().parents[1]
FAMILIES = ('backyard', 'earn-max', 'retail', 'observer', 'telegram', 'web', 'admin', 'stats', 'realtime')
BINARY = dict.fromkeys(('backyard', 'earn-max', 'retail'), 'loyal-engine')
BINARY.update({family: 'loyal-' + family for family in ('observer', 'telegram', 'web', 'admin', 'stats')})
BINARY['realtime'] = 'loyal-yield-realtime'
SHA = re.compile('[0-9a-f]{40}')
LEDGER_MIGRATION = re.compile(r'^migrations/(yield|timescale)/(\d{4})_([a-z0-9_]+)\.sql$')
DRIZZLE_SQL = re.compile(r'^web/apps/telegram/drizzle/([^/]+)\.sql$')
DRIZZLE_SNAPSHOT = re.compile(r'^web/apps/telegram/drizzle/meta/(\d{4})_snapshot\.json$')
DRIZZLE_JOURNAL = 'web/apps/telegram/drizzle/meta/_journal.json'
BOX = re.search(r'^BOX_SSH=(\S+)$', (ROOT / 'deploy/aws/boxes/loyal-main.conf').read_text(), re.M).group(1)
SUDO = {}
CI_EXEC = {}
CI_EXEC_BIN = '/usr/local/sbin/loyal-ci-exec'


def ci_exec_enabled():
    val = os.environ.get('LOYAL_CI_EXEC', '').strip().lower()
    return val in ('1', 'true', 'yes', CI_EXEC_BIN)


def is_ci_exec(host):
    return CI_EXEC.get(host, False) or ci_exec_enabled()


def run(*args, capture=True, **kwargs):
    result = subprocess.run(args, cwd=kwargs.pop('cwd', ROOT), text=True, check=True,
                            stdout=subprocess.PIPE if capture else None, **kwargs)
    return result.stdout.strip() if capture else None


def git_show_bytes(rev, path):
    return subprocess.run(('git', 'show', f'{rev}:{path}'), cwd=ROOT, check=True, stdout=subprocess.PIPE).stdout


def ssh(host, *args, login=False, env_vars=None, **kwargs):
    sudo = () if login else SUDO.get(host, ('sudo', '-n') if args and args[0] == CI_EXEC_BIN else ())
    env_prefix = ('env', *(f'{k}={v}' for k, v in env_vars.items())) if env_vars else ()
    remote = (*env_prefix, *args) if login else (*env_prefix, *sudo, *args)
    try:
        return run('ssh', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=10', host, shlex.join(remote), **kwargs)
    except subprocess.CalledProcessError as error:
        is_health = (
            (len(args) > 1 and args[0] == 'python3' and args[1].endswith('/rollout-health.py'))
            or (len(args) > 2 and args[0] == CI_EXEC_BIN and args[1] == 'rollout-health'
                and args[2].endswith('/rollout-health.py'))
        )
        if is_health:
            for line in (error.stdout or '').splitlines():
                if line.startswith('ROLLOUT BLOCKED: '):
                    raise RuntimeError(line) from None
        raise


def rollout_health(host, stage, *args, **kwargs):
    script = stage + '/rollout-health.py'
    if is_ci_exec(host):
        return ssh(host, CI_EXEC_BIN, 'rollout-health', script, *args, **kwargs)
    return ssh(host, 'python3', script, *args, **kwargs)


def require_head(sha):
    run('git', 'fetch', '-q', 'origin', 'main')
    if run('git', 'rev-parse', 'origin/main') != sha:
        raise RuntimeError('main advanced; refusing a superseded release')


def parse_diff_entries(changes):
    entries = []
    for line in changes.splitlines():
        if not line.strip():
            continue
        status, separator, path = line.partition('\t')
        entries.append((status if separator else '', path if separator else line))
    return entries


def is_verifiable_migration(status, path):
    if status == 'A' and (LEDGER_MIGRATION.fullmatch(path) or DRIZZLE_SQL.fullmatch(path) or DRIZZLE_SNAPSHOT.fullmatch(path)):
        return True
    return status == 'M' and path == DRIZZLE_JOURNAL


def verify_drizzle_journal(previous, sha, applied_app):
    if not isinstance(applied_app, (list, set, tuple)):
        return False, set()
    applied_hashes = {item for item in applied_app if isinstance(item, str) and item}
    try:
        prev_doc = json.loads(git_show_bytes(previous, DRIZZLE_JOURNAL).decode('utf-8'))
        curr_doc = json.loads(git_show_bytes(sha, DRIZZLE_JOURNAL).decode('utf-8'))
    except (subprocess.CalledProcessError, UnicodeDecodeError, ValueError):
        return False, set()
    if not isinstance(prev_doc, dict) or not isinstance(curr_doc, dict):
        return False, set()
    prev_entries = prev_doc.get('entries')
    curr_entries = curr_doc.get('entries')
    if (not isinstance(prev_entries, list) or not isinstance(curr_entries, list)
            or len(curr_entries) <= len(prev_entries)
            or curr_entries[:len(prev_entries)] != prev_entries):
        return False, set()
    if {k: v for k, v in prev_doc.items() if k != 'entries'} != {k: v for k, v in curr_doc.items() if k != 'entries'}:
        return False, set()
    added_tags = set()
    for entry in curr_entries[len(prev_entries):]:
        if not isinstance(entry, dict):
            return False, set()
        tag = entry.get('tag')
        if not isinstance(tag, str) or not re.fullmatch(r'[0-9A-Za-z_-]+', tag):
            return False, set()
        try:
            sql_bytes = git_show_bytes(sha, f'web/apps/telegram/drizzle/{tag}.sql')
        except subprocess.CalledProcessError:
            return False, set()
        if hashlib.sha256(sql_bytes).hexdigest() not in applied_hashes:
            return False, set()
        added_tags.add(tag)
    return True, added_tags


def verify_schema_or_unit_changes(previous, sha, entries, applied_migrations):
    if not isinstance(applied_migrations, dict):
        return [path for _, path in entries], False
    blocking = []
    verified_worker_migrations = False
    journal_result = None
    applied_app = applied_migrations.get('app')
    applied_app_hashes = (
        {item for item in applied_app if isinstance(item, str) and item}
        if isinstance(applied_app, (list, set, tuple)) else None
    )

    def check_journal():
        nonlocal journal_result
        if journal_result is None:
            journal_result = verify_drizzle_journal(previous, sha, applied_app)
        return journal_result

    for status, path in entries:
        match = LEDGER_MIGRATION.fullmatch(path)
        if match:
            if status != 'A':
                blocking.append(path)
                continue
            db, version_str, name = match.group(1), str(int(match.group(2))), match.group(3)
            ledger = applied_migrations.get(db)
            row = ledger.get(version_str) if isinstance(ledger, dict) else None
            try:
                expected_hash = hashlib.sha256(git_show_bytes(sha, path)).hexdigest()
            except subprocess.CalledProcessError:
                blocking.append(path)
                continue
            if isinstance(row, dict) and row.get('name') == name and row.get('checksum') == expected_hash:
                verified_worker_migrations = True
            else:
                blocking.append(path)
            continue

        if DRIZZLE_SQL.fullmatch(path):
            if status != 'A' or applied_app_hashes is None:
                blocking.append(path)
                continue
            try:
                expected_hash = hashlib.sha256(git_show_bytes(sha, path)).hexdigest()
            except subprocess.CalledProcessError:
                blocking.append(path)
                continue
            if expected_hash not in applied_app_hashes:
                blocking.append(path)
            continue

        if path == DRIZZLE_JOURNAL:
            if status != 'M' or not check_journal()[0]:
                blocking.append(path)
            continue

        snap = DRIZZLE_SNAPSHOT.fullmatch(path)
        if snap:
            ok, added_tags = check_journal() if status == 'A' else (False, set())
            if not (ok and any(tag.startswith(snap.group(1) + '_') for tag in added_tags)):
                blocking.append(path)
            continue

        blocking.append(path)

    return blocking, verified_worker_migrations


def check_previous(family, before, sha, expected_digest=None, applied_migrations=None):
    if before.get('process_age_seconds', -1) < 60:
        raise RuntimeError(f'{family}: process must be stable for 60 seconds before deployment')
    previous = before['release']
    if SHA.fullmatch(previous) is None:
        raise RuntimeError(f'{family}: invalid previous release')
    if previous == sha and expected_digest and before['binary_sha256'] != expected_digest:
        raise RuntimeError(f'{family}: this SHA already runs different bytes; require a new commit')
    run('git', 'cat-file', '-e', previous + '^{commit}')
    # A deployment must not silently replace an unmerged or newer production build.
    run('git', 'merge-base', '--is-ancestor', previous, sha)
    changes = run('git', 'diff', '--name-status', '--no-renames', previous, sha, '--',
                  'migrations/', 'web/apps/telegram/drizzle/',
                  'web/apps/web/src/lib/yield-optimization/migrations/', 'deploy/hetzner/systemd/')
    if not changes:
        return False
    entries = parse_diff_entries(changes)
    ledgers = None
    if any(is_verifiable_migration(status, path) for status, path in entries):
        ledgers = applied_migrations() if callable(applied_migrations) else applied_migrations
    blocking, verified_worker_migrations = verify_schema_or_unit_changes(previous, sha, entries, ledgers)
    if blocking:
        details = '\n'.join(blocking)
        raise RuntimeError(f'{family}: schema or service configuration changed since its release; explicit rollout required:\n{details}')
    return verified_worker_migrations


def summary(message):
    print(message, flush=True)
    if path := os.environ.get('GITHUB_STEP_SUMMARY'):
        with open(path, 'a') as out:
            out.write(message + '\n\n')


def rollback(host, stage, family, sha, before):
    previous = before['release']
    if previous == sha:
        summary(f'{family}: already ran this release; no different release to restore.')
        return
    summary(f'{family}: requesting guarded restoration to {previous}.')
    if is_ci_exec(host):
        if family == 'realtime':
            ssh(host, CI_EXEC_BIN, 'activate-realtime', stage + '/activate-realtime.sh',
                previous, before['binary_sha256'],
                env_vars={'LOYAL_DEPLOY_EXPECTED_RELEASE': sha}, capture=False)
        else:
            ssh(host, CI_EXEC_BIN, 'activate', family, previous, before['binary_sha256'], 'running',
                env_vars={'LOYAL_DEPLOY_EXPECTED_RELEASE': sha}, capture=False)
    else:
        script = f'/opt/loyal/releases/{family}/{sha}/activate.sh'
        args = ('/bin/sh', script, family, previous, before['binary_sha256'], 'running')
        if family == 'realtime':
            args = ('/bin/bash', stage + '/activate-realtime.sh', previous, before['binary_sha256'])
        ssh(host, 'systemd-run', '--quiet', '--wait', '--pipe', '--collect',
            f'--setenv=LOYAL_DEPLOY_EXPECTED_RELEASE={sha}', *args, capture=False)
    restored = json.loads(rollout_health(host, stage, 'snapshot', family))
    if restored['release'] != previous or restored['binary_sha256'] != before['binary_sha256']:
        raise RuntimeError(f'{family}: restoration could not be verified')
    summary(f'{family}: previous binary restored and service health verified.')


def target_goarch(host):
    """The target's architecture, decided by deploy-workers.sh's goarch_of."""
    machine = os.environ.get('LOYAL_DEPLOY_GOARCH') or ssh(host, 'uname', '-m', login=True)
    function = re.search(r'^goarch_of\(\) \{\n.*?^\}$', (ROOT / 'scripts/deploy-workers.sh').read_text(), re.M | re.S)
    return run('bash', '-c', function.group(0) + '\nhost=$1; goarch_of "$2"; printf %s "$goarch"', 'goarch_of', host, machine)


def check_directory(directory, services):
    manifests = sorted({('workers' if family in FAMILIES[:5] else family) + '-SHA256SUMS' for family in services})
    run('sha256sum', '-c', *manifests, cwd=directory)
    for name in {BINARY[family] for family in services}:
        if not (directory / name).is_file():
            raise RuntimeError(f'missing verified artifact {name}')
    return {family: hashlib.sha256((directory / BINARY[family]).read_bytes()).hexdigest() for family in services}


def verify_artifacts(services):
    """Host-free: every architecture present in the artifact is checked and made read-only."""
    root = os.environ.get('LOYAL_DEPLOY_ARTIFACT_DIR')
    if not root:
        raise RuntimeError('LOYAL_DEPLOY_ARTIFACT_DIR must contain this run\'s verified artifacts')
    root = Path(root)
    for directory in (root, root / 'arm64'):
        if directory == root or directory.is_dir():
            check_directory(directory, services)
            for binary in directory.glob('loyal-*'):
                binary.chmod(0o555)
            summary(f'verified {directory}')


def rollout(sha, preflight_only=False, services=FAMILIES):
    if os.environ.get('LOYAL_DEPLOY_DRY_RUN'):
        raise RuntimeError('LOYAL_DEPLOY_DRY_RUN does not make this script a dry run; unset it and use --preflight-only')
    if (not isinstance(services, (list, tuple)) or any(not isinstance(family, str) or family not in FAMILIES for family in services)
            or len(set(services)) != len(services)):
        raise RuntimeError('invalid production service selection')
    if SHA.fullmatch(sha) is None or run('git', 'rev-parse', 'HEAD') != sha:
        raise RuntimeError('run from the exact full merged commit SHA')
    require_head(sha)
    if not services:
        summary('No production services changed. No host access or deployment performed.')
        return
    host = os.environ.get('LOYAL_WORKERS_SSH') or BOX
    artifacts, digests = Path(), {}
    if not preflight_only:
        root = os.environ.get('LOYAL_DEPLOY_ARTIFACT_DIR')
        if not root:
            raise RuntimeError('LOYAL_DEPLOY_ARTIFACT_DIR must contain this run\'s verified artifacts')
        goarch = target_goarch(host)
        artifacts = Path(root) if goarch == 'amd64' else Path(root) / goarch
        digests = check_directory(artifacts, services)
        summary(f'{host} is {goarch}: deploying from {artifacts}')
    remote_user = ssh(host, 'id', '-un', login=True)
    use_ci_exec = remote_user == 'loyal-ci' or ci_exec_enabled()
    CI_EXEC[host] = use_ci_exec
    SUDO[host] = () if remote_user == 'root' and not use_ci_exec else ('sudo', '-n')
    stage = ssh(host, 'mktemp', '-d', '/tmp/loyal-rollout.XXXXXXXX', login=True)
    if not re.fullmatch(r'/tmp/loyal-rollout\.[a-zA-Z0-9]+', stage):
        raise RuntimeError('unexpected host staging directory')
    try:
        ssh(host, 'chmod', '755', stage, login=True)
        run('scp', '-q', *(str(ROOT / 'deploy/hetzner' / path) for path in
                          ('rollout-health.py', 'rollout-snapshot.sql', 'activate-realtime.sh')), host + ':' + stage + '/')
        # Finish every preflight before changing the first service.
        applied_migrations = None

        def load_applied_migrations():
            nonlocal applied_migrations
            if applied_migrations is None:
                applied_migrations = json.loads(rollout_health(host, stage, 'migrations'))
            return applied_migrations

        for family in services:
            before = json.loads(rollout_health(host, stage, 'snapshot', family))
            verified = check_previous(family, before, sha, digests.get(family), load_applied_migrations)
            note = ' (migrations verified applied)' if verified else ''
            summary(f'{family}: preflight passed on {before["release"]}{note}.')
        if preflight_only:
            summary('Read-only preflight passed for selected services. No deployment performed.')
            return
        for family in services:
            require_head(sha)
            before = json.loads(rollout_health(host, stage, 'snapshot', family))
            verified_worker_migrations = check_previous(family, before, sha, digests[family], load_applied_migrations)
            before['expected_binary_sha256'] = digests[family]
            baseline = stage + '/' + family + '.json'
            if use_ci_exec:
                ssh(host, CI_EXEC_BIN, 'baseline-write', baseline, input=json.dumps(before))
            else:
                ssh(host, 'tee', baseline, input=json.dumps(before))
            summary(f'{family}: deploying {sha}.')
            activated = False
            try:
                if family == 'realtime':
                    if use_ci_exec:
                        rt_stage = ssh(host, 'mktemp', '-d', '/tmp/loyal-stage.XXXXXXXX', login=True)
                        if not re.fullmatch(r'/tmp/loyal-(?:rollout|stage)\.[a-zA-Z0-9]+', rt_stage):
                            raise RuntimeError('unexpected host staging directory')
                        try:
                            ssh(host, 'chmod', '755', rt_stage, login=True)
                            run('scp', '-q', str(artifacts / BINARY[family]), host + ':' + rt_stage + '/loyal-yield-realtime')
                            ssh(host, CI_EXEC_BIN, 'stage-dir', rt_stage, 'realtime', sha)
                        finally:
                            ssh(host, CI_EXEC_BIN, 'cleanup-stage', rt_stage)
                        ssh(host, CI_EXEC_BIN, 'activate-realtime', stage + '/activate-realtime.sh',
                            sha, digests[family],
                            env_vars={'LOYAL_DEPLOY_EXPECTED_RELEASE': before['release']}, capture=False)
                    else:
                        directory = '/opt/loyal/releases/realtime/' + sha
                        run('scp', '-q', str(artifacts / BINARY[family]), host + ':' + stage + '/loyal-yield-realtime')
                        ssh(host, 'mkdir', '-p', directory)
                        ssh(host, 'cp', stage + '/loyal-yield-realtime', directory + '/loyal-yield-realtime')
                        ssh(host, 'systemd-run', '--quiet', '--wait', '--pipe', '--collect',
                            f'--setenv=LOYAL_DEPLOY_EXPECTED_RELEASE={before["release"]}',
                            '/bin/bash', stage + '/activate-realtime.sh', sha, digests[family], capture=False)
                else:
                    env = dict(os.environ, LOYAL_DEPLOY_REQUIRE_HEAD='1', LOYAL_DEPLOY_EXPECTED_RELEASE=before['release'])
                    if use_ci_exec:
                        env['LOYAL_CI_EXEC'] = '1'
                    deploy_args = ['bash', 'scripts/deploy-workers.sh', family, sha]
                    if verified_worker_migrations and family not in ('web', 'admin', 'stats'):
                        deploy_args.append('--migrations-applied')
                    run(*deploy_args, env=env, capture=False)
                activated = True
                rollout_health(host, stage, 'watch', family, '--sha', sha, '--baseline', baseline, capture=False)
            except Exception:
                summary(f'ROLLOUT HALTED at {family}. Remaining services will not deploy.')
                if not activated:
                    summary(f'{family}: activation did not report success. Inspect its host log for the guarded restoration result; no second activation attempted.')
                    raise
                try:
                    rollback(host, stage, family, sha, before)
                except Exception:
                    summary(f'{family}: safe restoration could not be verified. Preserve pending work and inspect host deployment logs; no further restart attempted.')
                raise
            summary(f'{family}: {sha} verified through the post-deploy watch.')
    finally:
        if use_ci_exec:
            ssh(host, CI_EXEC_BIN, 'cleanup-stage', stage)
        else:
            ssh(host, 'rm', '-rf', '--', stage)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('sha')
    parser.add_argument('--preflight-only', action='store_true')
    parser.add_argument('--verify-artifacts', action='store_true',
                        help="check every architecture in the artifact without any host access, make its binaries read-only, deploy nothing")
    parser.add_argument('--services-json', default=json.dumps(FAMILIES))
    args = parser.parse_args()
    try:
        if args.verify_artifacts:
            selected = json.loads(args.services_json)
            if selected:
                verify_artifacts(selected)
        else:
            rollout(args.sha, args.preflight_only, json.loads(args.services_json))
    except Exception as error:
        summary('ROLLOUT FAILED: ' + str(error))
        sys.exit(1)
