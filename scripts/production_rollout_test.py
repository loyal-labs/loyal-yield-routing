#!/usr/bin/env python3
"""Exercise rollout decisions with fake host/process boundaries, never production."""
import copy
import hashlib
import importlib.util
import io
import json
import os
import re
import shlex
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[1]


def load(name, path):
    spec = importlib.util.spec_from_file_location(name, ROOT / path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


health = load('rollout_health', 'deploy/hetzner/rollout-health.py')
rollout = load('production_rollout', 'scripts/production-rollout.py')
OLD, NEW = 'a' * 40, 'b' * 40


def sample(release=OLD, invocation='old', at=1000):
    return {'family': 'backyard', 'release': release, 'invocation': invocation,
            'restarts': 0, 'process_age_seconds': 3600,
            'at': at, 'cursor': 'cursor-before', 'binary_sha256': 'c' * 64,
            'lane_observed_at': at, 'failures': {},
            'vault': {'observed_at': at, 'intent_fingerprint': 'same', 'inflight': 0}}


class RolloutTest(unittest.TestCase):
    def test_deploy_dry_run_variable_is_refused_before_anything_runs(self):
        with patch.dict(os.environ, {'LOYAL_DEPLOY_DRY_RUN': '1'}), patch.object(rollout, 'run') as run, \
                self.assertRaisesRegex(RuntimeError, '--preflight-only'):
            rollout.rollout(NEW)
        run.assert_not_called()


class HealthTest(unittest.TestCase):
    def test_unprovisioned_notification_credentials_block_before_decryption(self):
        installed = 'WEB_APP_DATABASE_URL WEB_YIELD_DATABASE_URL TIMESCALEDB_URL WEB_SOLANA_RPC_URL'
        references = {name: '/etc/credstore.encrypted/' + name for name in installed.split()}
        with patch.object(health, 'credential_references', return_value=references), \
             patch.object(health, 'command') as command, \
             self.assertRaisesRegex(RuntimeError, 'ONESIGNAL_REST_API_KEY'):
            health.check_credentials('loyal-web-cron@earn-yield-joy.service', health.CRONS['earn-yield-joy'])
        command.assert_not_called()

    def test_credential_reset_and_empty_values_are_not_treated_as_configured(self):
        unit = '[Service]\nLoadCredentialEncrypted=OLD:/etc/credstore.encrypted/old\nLoadCredentialEncrypted=\nLoadCredentialEncrypted=NEW:/etc/credstore.encrypted/new\n'
        with patch.object(health, 'command', return_value=unit):
            self.assertEqual(health.credential_references('service'), {'NEW': '/etc/credstore.encrypted/new'})
        with patch.object(health, 'credential_references', return_value={'NEW': '/etc/credstore.encrypted/new'}), \
             patch.object(health, 'command', return_value='\n'), self.assertRaisesRegex(RuntimeError, 'empty credential NEW'):
            health.check_credentials('service', 'NEW')

    def test_production_credential_reads_require_an_explicit_requirement_or_fallback(self):
        # These features deliberately proxy to the legacy app, use HS256, stay off,
        # or are mounted only via a temporary drop-in during key-rotation windows.
        optional = {'AUTH_JWT_RS256_PUBLIC_KEY', 'AUTH_JWT_RS256_PRIVATE_KEY', 'EARN_MAX_INVITE_CODE_HASHES',
                    'PUSH_DEBUG_SECRET', 'MIXPANEL_COHORT_WEBHOOK_SECRET', 'SOLANA_WEEK_NOTIFY_SECRET',
                    'LIBRARY_UPLOAD_TOKEN', 'STATS_SLACK_WEBHOOK_URL', 'RESEND_API_KEY',
                    'LOYAL_ADMIN_SOLANA_RPC_URL', 'MESSAGE_ENCRYPTION_KEY_PREV'}
        declared = set(' '.join([*health.CREDENTIALS.values(), *health.CRONS.values()]).split()) | optional
        reads = set()
        for directory in ('engine', 'observer', 'telegram', 'web', 'admin', 'stats'):
            for path in (ROOT / 'go/workers/cmd' / ('loyal-' + directory)).glob('*.go'):
                if path.name.endswith('_test.go'):
                    continue
                for call in re.findall(r'(?:OptionalCredential|Credential|optionalCredential)\([^\n]+', path.read_text()):
                    reads.update(re.findall(r'"([A-Z][A-Z0-9_]+)"', call))
        self.assertFalse(reads - declared, f'new credential requirements need a rollout contract: {reads - declared}')

    def test_cron_failures_stale_runs_disabled_timers_and_recovery_pins_block(self):
        good = {'Result': 'success', 'ExecMainStatus': '0', 'ActiveState': 'inactive',
                'ExecMainStartTimestampMonotonic': '900000000', 'ExecMainExitTimestampMonotonic': '950000000',
                'ExecStart': f'/opt/loyal/releases/web/{NEW}/loyal-web cron earn-yield-joy'}
        for change, timer_change, expected in (
            ({'Result': 'exit-code', 'ExecMainStatus': '1'}, {}, 'scheduled job failed'),
            ({'ActiveState': 'failed'}, {}, 'scheduled job failed'),
            ({'ExecMainExitTimestampMonotonic': '0'}, {}, 'no recent scheduled run'),
            ({'ActiveState': 'activating', 'ExecMainStartTimestampMonotonic': '0',
              'InactiveExitTimestampMonotonic': '1399999999'}, {}, 'no recent scheduled run'),
            ({'ActiveState': 'activating', 'ExecMainStartTimestampMonotonic': '0'}, {}, 'no recent scheduled run'),
            ({'ActiveState': 'active', 'ExecMainStartTimestampMonotonic': '1399999999'}, {}, 'no recent scheduled run'),
            ({'ActiveState': 'active', 'ExecMainStartTimestampMonotonic': '1400000000'}, {}, None),
            ({'ExecMainStartTimestampMonotonic': '100000000', 'ExecMainExitTimestampMonotonic': '199999999'}, {}, 'no recent scheduled run'),
            ({'ExecMainStartTimestampMonotonic': '100000000', 'ExecMainExitTimestampMonotonic': '200000000'}, {}, None),
            ({'ExecMainExitTimestampMonotonic': '2000000001'}, {}, 'no recent scheduled run'),
            ({'ExecStart': f'/opt/loyal/releases/web/{OLD}/loyal-web cron earn-yield-joy'}, {}, 'recovery override'),
            ({}, {'UnitFileState': 'disabled'}, 'timer'),
            ({}, {}, None),
        ):
            state = dict(good, **change)
            timer = dict({'ActiveState': 'active', 'UnitFileState': 'enabled'}, **timer_change)
            with self.subTest(change=change, timer=timer), \
                 patch.object(health, 'cron_jobs', return_value=['earn-yield-joy']), \
                 patch.object(health, 'unit_properties', side_effect=[timer, state]), \
                 patch.object(health.time, 'monotonic', return_value=2000), \
                 patch.object(health, 'command', return_value='-- cursor: cron-now'):
                if expected:
                    with self.assertRaisesRegex(RuntimeError, expected):
                        health.cron_snapshot(NEW)
                else:
                    self.assertEqual(health.cron_snapshot(NEW)['earn-yield-joy']['completed'], state['ActiveState'] == 'inactive')

    def test_cron_startup_waits_for_the_executable_to_finish(self):
        job = 'earn-max-referral-fees'
        before = {job: {'cursor': 'preflight'}}
        for active, started, finished, sampled_at in (
            ('activating', 0, 0, 1000.464966),
            ('activating', 1000759141, 0, 1000.760000),
            ('inactive', 1000759141, 1000763306, 1000.764000),
        ):
            state = {'ActiveState': active, 'Result': 'success', 'ExecMainStatus': '0',
                     'InactiveExitTimestampMonotonic': '1000421724', 'ExecMainStartTimestampMonotonic': str(started),
                     'ExecMainExitTimestampMonotonic': str(finished), 'ExecStart': f'/opt/loyal/releases/web/{NEW}/loyal-web cron {job}'}

            def properties(unit, fields):
                if unit.endswith('.timer'):
                    return {'ActiveState': 'active', 'UnitFileState': 'enabled'}
                clock.return_value = sampled_at
                return {key: state[key] for key in fields.split(',')}

            with self.subTest(active=active, started=started), \
                 patch.object(health, 'cron_jobs', return_value=[job]), \
                 patch.object(health, 'unit_properties', side_effect=properties), \
                 patch.object(health.time, 'monotonic', return_value=1000.4) as clock, \
                 patch.object(health.time, 'time', return_value=10000 + sampled_at), \
                 patch.object(health, 'journal_failures', return_value=[]) as journal, \
                 patch.object(health, 'command', return_value='-- cursor: sampled'):
                result = health.cron_snapshot(NEW, before)[job]
                self.assertEqual(result['completed'], active == 'inactive')
                self.assertAlmostEqual(result['started_at'], 10000 + started / 1e6 if started else 0)
                journal.assert_called_once_with(f'loyal-web-cron@{job}.service', 'preflight')

    def test_cron_wallet_failures_and_partial_failure_summaries_stop_watch(self):
        for event in ({'msg': '[earn-yield-joy] wallet failed', 'level': 'WARN'},
                      {'msg': '[earn-yield-joy] mixpanel track failed', 'level': 'WARN'},
                      {'processed': 20, 'errors': 1},
                      {'processed': 20, 'errors': 0, 'undelivered': 1}):
            with patch.object(health, 'command', return_value=json.dumps({'MESSAGE': json.dumps(event)})):
                self.assertTrue(health.journal_failures('loyal-web-cron@earn-yield-joy.service', 'cursor'))

    def test_push_failure_stops_web_and_cron_watch_even_when_other_devices_accepted(self):
        event = {'msg': '[wallet-push] push send failed', 'level': 'WARN'}
        for unit in ('loyal-web.service', 'loyal-web-cron@earn-yield-joy.service'):
            with self.subTest(unit=unit), \
                 patch.object(health, 'command', return_value=json.dumps({'MESSAGE': json.dumps(event)})):
                self.assertTrue(health.journal_failures(unit, 'cursor'))
        summary = {'processed': 20, 'errors': 0, 'undelivered': 0, 'unregistered': 2, 'unavailable': 1}
        with patch.object(health, 'command', return_value=json.dumps({'MESSAGE': json.dumps(summary)})):
            self.assertEqual(health.journal_failures('loyal-web-cron@earn-yield-joy.service', 'cursor'), [])

    def test_web_watch_waits_for_scheduled_execution_of_the_new_release(self):
        before = sample()
        before.update(family='web', crons={'earn-yield-joy': {'started_at': 900, 'completed': True}})
        del before['vault']
        current = dict(before, release=NEW, invocation='new', at=1003, lane_observed_at=1003)
        self.assertFalse(health.check_sample(before, current, NEW, 1002))
        current['crons'] = {'earn-yield-joy': {'started_at': 1003, 'completed': False}}
        self.assertFalse(health.check_sample(before, current, NEW, 1002))
        current['crons']['earn-yield-joy']['completed'] = True
        self.assertTrue(health.check_sample(before, current, NEW, 1002))

    def test_database_uses_decoded_credentials_without_arguments_or_session_options(self):
        with tempfile.TemporaryDirectory() as directory:
            url = 'postgresql://rollout:p%40ss@db.example:6432/loyal?sslmode=require'
            (Path(directory) / 'BACKYARD_DATABASE_URL').write_text(url)
            data = {'observed_at': '2026-11-12T20:00:00Z', 'observed_slot': 42,
                    'position': {'collateral': '1', 'debt': '0', 'status': 'active'},
                    'targets': [], 'exits': [], 'permissions': [], 'recovery': 0, 'failed_or_held': 0, 'inflight': 0}
            with patch.dict(os.environ, {'CREDENTIALS_DIRECTORY': directory, 'PGOPTIONS': '-c default_transaction_read_only=on'}), \
                 patch.object(health, 'command', return_value=json.dumps(data)) as command:
                result = health.database_snapshot('backyard', 0)
            env = command.call_args.kwargs['env']
            self.assertEqual((env['PGHOST'], env['PGPORT'], env['PGDATABASE']), ('db.example', '6432', 'loyal'))
            self.assertEqual(env['PGPASSWORD'], 'p@ss')
            self.assertNotIn('PGOPTIONS', env)
            self.assertNotIn(url, str(command.call_args.args))
            self.assertEqual(result['observed_slot'], 42)

    def test_new_process_requires_fresh_observation(self):
        before, current = sample(), sample(NEW, 'new', 1001)
        self.assertFalse(health.check_sample(before, current, NEW, 1002))
        current['lane_observed_at'] = current['vault']['observed_at'] = 1003
        self.assertTrue(health.check_sample(before, current, NEW, 1002))

    def test_wrong_release_restart_failure_and_permission_change_stop_watch(self):
        for mutate in (
            lambda s: s.update(release=OLD),
            lambda s: s.update(binary_sha256='d' * 64),
            lambda s: s.update(invocation='restarted'),
            lambda s: s['failures'].update({'loyal_family_failed_total{code="timeout"}': 1}),
            lambda s: s['vault'].update(intent_fingerprint='changed'),
        ):
            before, previous = sample(), sample(NEW, 'new', 1003)
            current = copy.deepcopy(previous)
            mutate(current)
            with self.assertRaises(RuntimeError):
                health.check_sample(before, current, NEW, 1002, previous)

    def test_existing_process_historical_failures_do_not_mask_a_new_failure(self):
        before = sample(NEW)
        before['failures'] = {'failed': 5}
        current = copy.deepcopy(before)
        self.assertTrue(health.check_sample(before, current, NEW, 999))
        current['failures']['failed'] = 6
        with self.assertRaisesRegex(RuntimeError, 'failure counter'):
            health.check_sample(before, current, NEW, 999)

    def test_historical_restarts_allow_stable_process_but_new_restarts_stop_immediately(self):
        before = dict(sample(NEW), restarts=3)
        self.assertTrue(health.check_sample(before, dict(before), NEW, 999))
        self.assertTrue(health.check_sample(before, sample(NEW, 'new'), NEW, 999))
        for current in (dict(before, restarts=4), dict(sample(NEW, 'new'), restarts=1)):
            with self.assertRaisesRegex(RuntimeError, 'restart counter'):
                health.check_sample(before, current, NEW, 999)

    def test_failed_nav_at_info_level_is_still_failure(self):
        for event in ({'msg': 'backyard_operation_failed_after_send', 'level': 'INFO'},
                      {'msg': 'backyard_worker_exit', 'level': 'WARN'},
                      {'msg': 'some_error', 'level': 'ERROR'}):
            with patch.object(health, 'command', return_value=json.dumps({'MESSAGE': json.dumps(event)})):
                self.assertTrue(health.journal_failures('loyal-backyard.service', 'cursor'))

    def test_normal_wait_is_not_a_failed_operation(self):
        entry = {'MESSAGE': json.dumps({'msg': 'backyard_heartbeat', 'hold': 'no_room', 'level': 'INFO'})}
        with patch.object(health, 'command', return_value=json.dumps(entry)):
            self.assertEqual(health.journal_failures('loyal-backyard.service', 'cursor'), [])

    def test_only_expected_old_web_metrics_cancellation_is_normal_shutdown(self):
        for unit, invocation, stopping, error, failed in (
            ('loyal-web.service', 'old', 'old', 'context canceled', False),
            ('loyal-web.service', 'new', 'old', 'context canceled', True),
            ('loyal-web.service', 'old', None, 'context canceled', True),
            ('loyal-web.service', 'old', 'old', 'listen failed', True),
            ('loyal-backyard.service', 'old', 'old', 'context canceled', True),
        ):
            with self.subTest(unit=unit, invocation=invocation, stopping=stopping, error=error):
                entry = {'_SYSTEMD_INVOCATION_ID': invocation,
                         'MESSAGE': json.dumps({'msg': 'loyal-web metrics', 'level': 'ERROR', 'error': error})}
                with patch.object(health, 'command', return_value=json.dumps(entry)):
                    self.assertEqual(bool(health.journal_failures(unit, 'cursor', stopping)), failed)

    def test_retiring_backyard_exit_quote_diagnostic_errors_do_not_block_cutover(self):
        for unit, invocation, stopping, event, failed in (
            ('loyal-backyard.service', 'old', 'old', {'msg': 'backyard_exit_quote_comparison_unavailable', 'level': 'ERROR', 'code': 'exit_comparison_unknown_proceeds_mint'}, False),
            ('loyal-earn-max.service', 'old', 'old', {'msg': 'backyard_exit_quote_outlier', 'level': 'ERROR'}, False),
            ('loyal-earn-max.service', 'old', 'old', {'msg': 'backyard_exit_quote_comparison_unavailable', 'level': 'ERROR', 'code': 'timeout'}, False),
            ('loyal-backyard.service', 'new', 'old', {'msg': 'backyard_exit_quote_comparison_unavailable', 'level': 'ERROR', 'code': 'exit_comparison_unknown_proceeds_mint'}, True),
            ('loyal-earn-max.service', 'new', 'old', {'msg': 'backyard_exit_quote_outlier', 'level': 'ERROR'}, True),
            ('loyal-backyard.service', 'old', None, {'msg': 'backyard_exit_quote_outlier', 'level': 'ERROR'}, True),
            ('loyal-backyard.service', 'old', 'old', {'msg': 'backyard_operation_failed_after_send', 'level': 'ERROR'}, True),
            ('loyal-retail.service', 'old', 'old', {'msg': 'backyard_exit_quote_outlier', 'level': 'ERROR'}, True),
        ):
            with self.subTest(unit=unit, invocation=invocation, stopping=stopping, event=event):
                entry = {'_SYSTEMD_INVOCATION_ID': invocation, 'MESSAGE': json.dumps(event)}
                with patch.object(health, 'command', return_value=json.dumps(entry)):
                    self.assertEqual(bool(health.journal_failures(unit, 'cursor', stopping)), failed)

    def test_retiring_retail_shutdown_cancel_does_not_block_cutover(self):
        for unit, invocation, stopping, event, failed in (
            ('loyal-retail.service', 'old', 'old', {'msg': 'retail lane tick failed', 'level': 'ERROR', 'family': 'lookup', 'lane': 'lookup_planner', 'error': 'getMultipleAccounts: rpc unavailable: context canceled'}, False),
            ('loyal-retail.service', 'old', 'old', {'msg': 'retail lane tick failed', 'level': 'ERROR', 'family': 'autodeposit', 'lane': 'autodeposit_control', 'error': 'context canceled'}, False),
            ('loyal-retail.service', 'new', 'old', {'msg': 'retail lane tick failed', 'level': 'ERROR', 'family': 'lookup', 'lane': 'lookup_planner', 'error': 'getMultipleAccounts: rpc unavailable: context canceled'}, True),
            ('loyal-retail.service', 'old', None, {'msg': 'retail lane tick failed', 'level': 'ERROR', 'family': 'lookup', 'lane': 'lookup_planner', 'error': 'getMultipleAccounts: rpc unavailable: context canceled'}, True),
            ('loyal-retail.service', 'old', 'old', {'msg': 'retail lane tick failed', 'level': 'ERROR', 'family': 'lookup', 'lane': 'lookup_planner', 'error': 'getMultipleAccounts: rpc unavailable: context deadline exceeded'}, True),
            ('loyal-retail.service', 'old', 'old', {'msg': 'unexpected error', 'level': 'ERROR', 'error': 'context canceled'}, True),
            ('loyal-backyard.service', 'old', 'old', {'msg': 'retail lane tick failed', 'level': 'ERROR', 'error': 'context canceled'}, True),
        ):
            with self.subTest(unit=unit, invocation=invocation, stopping=stopping, event=event):
                entry = {'_SYSTEMD_INVOCATION_ID': invocation, 'MESSAGE': json.dumps(event)}
                with patch.object(health, 'command', return_value=json.dumps(entry)):
                    self.assertEqual(bool(health.journal_failures(unit, 'cursor', stopping)), failed)

    def test_missing_and_nonfinite_metrics_cannot_satisfy_health(self):
        for raw in (b'not a metric', b'loyal_family_failed_total NaN'):
            response = unittest.mock.MagicMock()
            response.__enter__.return_value.read.return_value = raw
            with patch.object(health.urllib.request, 'urlopen', return_value=response), self.assertRaises(RuntimeError):
                health.metrics('backyard')

    def test_watch_returns_only_after_window_and_fresh_evidence(self):
        with tempfile.TemporaryDirectory() as directory:
            baseline = Path(directory) / 'before.json'
            baseline.write_text(json.dumps(sample()))
            clock = [1001]
            def sleep(seconds):
                clock[0] += seconds
            with patch.object(health.time, 'time', side_effect=lambda: clock[0]), \
                 patch.object(health.time, 'sleep', side_effect=sleep), \
                 patch.object(health, 'snapshot', side_effect=lambda *args, **kwargs: sample(NEW, 'new', clock[0])) as snapshot, \
                 patch('sys.stdout', new_callable=io.StringIO) as out:
                health.watch('backyard', NEW, baseline, seconds=10)
                self.assertEqual(clock[0], 1011)
                self.assertTrue(json.loads(out.getvalue())['fresh'])
                self.assertTrue(all(call.kwargs['stopping_invocation'] == 'old' for call in snapshot.call_args_list))

    def test_startup_wait_preserves_full_observation_window_and_has_a_deadline(self):
        for delay, expected, error in ((15, 1026, None), (65, 1061, 'startup observation timed out')):
            with self.subTest(delay=delay), tempfile.TemporaryDirectory() as directory:
                baseline = Path(directory) / 'before.json'
                baseline.write_text(json.dumps(sample()))
                clock = [1001]
                def sleep(seconds):
                    clock[0] += seconds
                def snapshot(*args, **kwargs):
                    current = sample(NEW, 'new', clock[0])
                    if clock[0] < 1001 + delay:
                        self.assertTrue(kwargs['allow_startup'])
                        current['lane_observed_at'] = 0
                    return current
                with patch.object(health.time, 'time', side_effect=lambda: clock[0]), \
                     patch.object(health.time, 'sleep', side_effect=sleep), \
                     patch.object(health, 'snapshot', side_effect=snapshot), \
                     patch('sys.stdout', new_callable=io.StringIO):
                    if error:
                        with self.assertRaisesRegex(RuntimeError, error):
                            health.watch('backyard', NEW, baseline, seconds=10)
                    else:
                        health.watch('backyard', NEW, baseline, seconds=10)
                self.assertEqual(clock[0], expected)

    def test_startup_wait_stops_on_failure_restart_or_changed_permissions(self):
        for mutate in (
            lambda s: s.update(invocation='restarted'),
            lambda s: s['failures'].update({'failed': 1}),
            lambda s: s['vault'].update(intent_fingerprint='changed'),
        ):
            with tempfile.TemporaryDirectory() as directory:
                baseline = Path(directory) / 'before.json'
                baseline.write_text(json.dumps(sample()))
                first = sample(NEW, 'new', 1001)
                first['lane_observed_at'] = 0
                second = copy.deepcopy(first)
                mutate(second)
                with patch.object(health.time, 'time', return_value=1001), \
                     patch.object(health.time, 'sleep') as sleep, \
                     patch.object(health, 'snapshot', side_effect=[first, second]), \
                     self.assertRaises(RuntimeError):
                    health.watch('backyard', NEW, baseline)
                sleep.assert_called_once_with(5)

    def test_startup_snapshot_keeps_vault_and_journal_guards_and_strict_preflight(self):
        binary = Path(f'/opt/loyal/releases/backyard/{NEW}/loyal-engine')
        state = 'ActiveState=active\nSubState=running\nNRestarts=3\nMainPID=123\nInvocationID=new\nExecMainStartTimestampMonotonic=1000000'
        for allow, lanes, failed, journal, error in (
            (False, {}, 0, [], 'observations are missing'),
            (True, {}, 0, [], None),
            (True, {'loyal_lane_last_success_timestamp_seconds': 0}, 0, [], None),
            (True, {}, 1, [], 'failed/held operation'),
            (True, {}, 0, ['error'], 'error/exit'),
            (True, {'loyal_lane_last_success_timestamp_seconds': 1}, 0, [], 'observation is stale'),
        ):
            with self.subTest(allow=allow, lanes=lanes, failed=failed, journal=journal):
                vault = dict(sample()['vault'], recovery=0, failed_or_held=failed)
                with patch.object(health, 'command', side_effect=[state, '-- cursor: now']), \
                     patch.object(health, 'journal_failures', return_value=journal) as journal_probe, \
                     patch.object(health, 'metrics', return_value=lanes), \
                     patch.object(health, 'vault_snapshot', return_value=vault) as probe, \
                     patch.object(health.time, 'time', return_value=1001), \
                     patch.object(Path, 'read_text', return_value=f'ExecStart={binary}'), \
                     patch.object(Path, 'resolve', return_value=binary), \
                     patch.object(Path, 'is_file', return_value=True), \
                     patch.object(Path, 'read_bytes', return_value=b'release'), \
                     patch.object(health.os, 'access', return_value=True):
                    if error:
                        with self.assertRaisesRegex(RuntimeError, error):
                            health.snapshot('backyard', 1000, 'cursor', allow_startup=allow, stopping_invocation='new')
                    else:
                        current = health.snapshot('backyard', 1000, 'cursor', allow_startup=allow, stopping_invocation='new')
                        self.assertEqual(current['lane_observed_at'], 0)
                        self.assertEqual(current['restarts'], 3)
                        probe.assert_called_once_with('backyard', 1000)
                        journal_probe.assert_called_once_with('loyal-backyard.service', 'cursor', None)

    def test_watch_stops_on_first_failure_without_waiting_out_window(self):
        with tempfile.TemporaryDirectory() as directory:
            baseline = Path(directory) / 'before.json'
            baseline.write_text(json.dumps(sample()))
            with patch.object(health.time, 'time', return_value=1001), \
                 patch.object(health.time, 'sleep') as sleep, \
                 patch.object(health, 'snapshot', side_effect=RuntimeError('held operation')), \
                 self.assertRaisesRegex(RuntimeError, 'held operation'):
                health.watch('backyard', NEW, baseline)
            sleep.assert_not_called()

    def test_unavailable_database_does_not_expose_child_diagnostics(self):
        result = subprocess.CompletedProcess(['psql'], 1, '', 'password=secret')
        with patch.object(health.subprocess, 'run', return_value=result), self.assertRaises(RuntimeError) as caught:
            health.command('psql', '-X')
        self.assertNotIn('secret', str(caught.exception))

    def test_migrations_snapshot_reads_all_ledgers_read_only_without_pg_env(self):
        yield_ledger = {'153': {'name': 'wire_size', 'checksum': 'a' * 64}}
        ts_ledger = {'11': {'name': 'reserve_states', 'checksum': 'b' * 64}}
        app_hashes = ['c' * 64]
        with patch.dict(os.environ, {'PGOPTIONS': '-c default_transaction_read_only=on', 'PGHOST': 'bad'}), \
             patch.object(health, 'command', side_effect=[json.dumps(yield_ledger), json.dumps(ts_ledger), json.dumps(app_hashes)]) as cmd:
            result = health.migrations_snapshot()
        self.assertEqual(result, {'yield': yield_ledger, 'timescale': ts_ledger, 'app': app_hashes})
        self.assertEqual(len(cmd.call_args_list), 3)
        for call in cmd.call_args_list:
            self.assertEqual(call.args[:3], ('runuser', '-u', 'postgres'))
            self.assertIn('BEGIN READ ONLY;', call.kwargs['input'])
            self.assertIn('SET LOCAL statement_timeout = 10000;', call.kwargs['input'])
            self.assertNotIn('PGOPTIONS', call.kwargs['env'])
            self.assertNotIn('PGHOST', call.kwargs['env'])
            self.assertEqual(call.kwargs['env']['PGAPPNAME'], 'loyal-rollout-check')
        with patch.object(health, 'command', return_value='[]'), self.assertRaisesRegex(RuntimeError, 'unexpected migration ledger shape'):
            health.migrations_snapshot()
        with patch.object(health, 'command', return_value=''), self.assertRaisesRegex(RuntimeError, 'migration ledger unavailable'):
            health.migrations_snapshot()


class PipelineTest(unittest.TestCase):
    def test_preflight_requires_a_stable_process(self):
        for age in (-1, 0, 59):
            with self.subTest(age=age), self.assertRaisesRegex(RuntimeError, 'stable for 60 seconds'):
                rollout.check_previous('backyard', dict(sample(), process_age_seconds=age), NEW)
        with patch.object(rollout, 'run', return_value=''):
            rollout.check_previous('backyard', dict(sample(), restarts=3, process_age_seconds=60), NEW)

    def test_remote_health_failure_preserves_only_its_sanitized_reason(self):
        error = subprocess.CalledProcessError(1, 'ssh', output='private output\nROLLOUT BLOCKED: loyal-observer.service restarted\nprivate output')
        with patch.object(rollout, 'run', side_effect=error):
            with self.assertRaises(RuntimeError) as caught:
                rollout.ssh('host', 'python3', '/tmp/release/rollout-health.py', 'snapshot', 'observer')
            self.assertEqual(str(caught.exception), 'ROLLOUT BLOCKED: loyal-observer.service restarted')
            with self.assertRaises(subprocess.CalledProcessError):
                rollout.ssh('host', 'python3', '/tmp/another-script.py')

    def exercise(self, fail_watch=None, fail_preflight=None, stale=False, fail_activation=None, services=rollout.FAMILIES):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        directory = Path(temp.name)
        for binary in {rollout.BINARY[family] for family in services}:
            (directory / binary).write_text('artifact')
        calls = []
        deployed = set()
        def run(*args, **kwargs):
            calls.append(args)
            if args[:3] == ('git', 'rev-parse', 'HEAD'):
                return NEW
            if args[:3] == ('git', 'rev-parse', 'origin/main'):
                return OLD if stale else NEW
            if args[:2] == ('git', 'diff'):
                return ''
            if args[:2] == ('bash', 'scripts/deploy-workers.sh'):
                if args[2] == fail_activation:
                    raise RuntimeError('activation refused')
                deployed.add(args[2])
            return ''
        def ssh(host, *args, **kwargs):
            calls.append(('ssh', *args))
            if args[0] == 'mktemp':
                return '/tmp/loyal-rollout.TEST'
            if args[0] == 'python3' and args[2] == 'snapshot':
                family = args[3]
                if family == fail_preflight:
                    raise RuntimeError('preflight failed')
                data = sample(NEW if family in deployed else OLD)
                data['family'] = family
                return json.dumps(data)
            if args[0] == 'systemd-run' and '/tmp/loyal-rollout.TEST/activate-realtime.sh' in args:
                deployed.add('realtime')
            if args[0] == 'python3' and args[2] == 'watch' and args[3] == fail_watch:
                raise RuntimeError('first failed operation')
            return ''
        with patch.object(rollout, 'run', side_effect=run), patch.object(rollout, 'ssh', side_effect=ssh), \
             patch.object(rollout, 'rollback') as rollback, patch.object(rollout, 'summary'), \
             patch.dict(os.environ, {'LOYAL_DEPLOY_ARTIFACT_DIR': str(directory)}):
            try:
                rollout.rollout(NEW, services=services)
                error = None
            except RuntimeError as caught:
                error = caught
            return calls, deployed, rollback.call_args_list, error

    def test_each_selected_service_leaves_every_other_service_untouched(self):
        for family in rollout.FAMILIES:
            with self.subTest(family=family):
                calls, deployed, restored, error = self.exercise(services=[family])
                self.assertIsNone(error)
                self.assertEqual(deployed, {family})
                observed = {call[4] for call in calls if call[:2] == ('ssh', 'python3') and call[3] in ('snapshot', 'watch')}
                self.assertEqual(observed, {family})
                manifests = next(call[2:] for call in calls if call[:2] == ('sha256sum', '-c'))
                self.assertEqual(manifests, (('workers' if family in rollout.FAMILIES[:5] else family) + '-SHA256SUMS',))
                self.assertFalse(restored)

    def test_empty_selection_uses_no_production_access(self):
        calls, deployed, restored, error = self.exercise(services=[])
        self.assertIsNone(error)
        self.assertFalse(deployed or restored)
        self.assertFalse(any(call[0] in ('ssh', 'scp', 'sha256sum') for call in calls))

    def test_invalid_selection_is_refused_before_any_command(self):
        for services in ('web', ['unknown'], ['web', 'web'], [{}]):
            with self.subTest(services=services), patch.object(rollout, 'run') as run, self.assertRaises(RuntimeError):
                rollout.rollout(NEW, services=services)
            run.assert_not_called()

    def test_success_requires_all_preflights_before_any_service_deploys(self):
        calls, deployed, restored, error = self.exercise()
        self.assertIsNone(error)
        self.assertEqual(deployed, set(rollout.FAMILIES))
        first_deploy = next(i for i, call in enumerate(calls) if call[:2] == ('bash', 'scripts/deploy-workers.sh'))
        checked = {call[4] for call in calls[:first_deploy] if call[:2] == ('ssh', 'python3') and call[3] == 'snapshot'}
        self.assertEqual(checked, set(rollout.FAMILIES))
        watches = [call[4] for call in calls if call[:2] == ('ssh', 'python3') and call[3] == 'watch']
        self.assertEqual(watches, list(rollout.FAMILIES))
        self.assertFalse(restored)

    def test_failed_watch_stops_before_next_service_and_requests_guarded_rollback(self):
        _, deployed, restored, error = self.exercise(fail_watch='backyard')
        self.assertIsNotNone(error)
        self.assertEqual(deployed, {'backyard'})
        self.assertEqual(len(restored), 1)
        self.assertEqual(restored[0].args[2], 'backyard')

    def test_late_preflight_failure_changes_no_service(self):
        _, deployed, restored, error = self.exercise(fail_preflight='realtime')
        self.assertIsNotNone(error)
        self.assertFalse(deployed)
        self.assertFalse(restored)

    def test_failed_activation_halts_without_a_second_activation(self):
        _, deployed, restored, error = self.exercise(fail_activation='backyard')
        self.assertIsNotNone(error)
        self.assertFalse(deployed)
        self.assertFalse(restored)

    def test_superseded_commit_never_reaches_host(self):
        calls, deployed, _, error = self.exercise(stale=True)
        self.assertIsNotNone(error)
        self.assertFalse(deployed)
        self.assertFalse(any(call[0] == 'ssh' for call in calls))

    def test_migration_or_unit_change_requires_explicit_rollout(self):
        for path in ('migrations/yield/0143_example.sql', 'deploy/hetzner/systemd/loyal-retail.service'):
            def run(*args, **kwargs):
                return path if args[:2] == ('git', 'diff') else ''
            with patch.object(rollout, 'run', side_effect=run), self.assertRaisesRegex(RuntimeError, 'explicit rollout'):
                rollout.check_previous('retail', sample(), NEW)

    def test_same_sha_cannot_silently_reuse_different_binary_bytes(self):
        with self.assertRaisesRegex(RuntimeError, 'different bytes'):
            rollout.check_previous('retail', sample(NEW), NEW, 'd' * 64)

    def test_applied_yield_and_timescale_migrations_pass_only_on_exact_added_checksum(self):
        for db, path, version, name in (
            ('yield', 'migrations/yield/0153_example_fix.sql', '153', 'example_fix'),
            ('timescale', 'migrations/timescale/0012_example_ts.sql', '12', 'example_ts'),
        ):
            sql = f'-- {path}\nSELECT 1;\n'.encode()
            digest = hashlib.sha256(sql).hexdigest()
            good_ledger = {db: {version: {'name': name, 'checksum': digest}}}
            with self.subTest(db=db):
                with patch.object(rollout, 'run', side_effect=lambda *a, **kw: f'A\t{path}' if a[:2] == ('git', 'diff') else ''), \
                     patch.object(rollout, 'git_show_bytes', return_value=sql):
                    self.assertTrue(rollout.check_previous('earn-max', sample(), NEW, applied_migrations=good_ledger))
                    for bad_ledger in (
                        None,
                        {db: {}},
                        {db: {version: {'name': name, 'checksum': '0' * 64}}},
                        {db: {version: {'name': 'other_name', 'checksum': digest}}},
                    ):
                        with self.assertRaisesRegex(RuntimeError, 'explicit rollout'):
                            rollout.check_previous('earn-max', sample(), NEW, applied_migrations=bad_ledger)
                for bad_status in ('M', 'D'):
                    with patch.object(rollout, 'run', side_effect=lambda *a, **kw: f'{bad_status}\t{path}' if a[:2] == ('git', 'diff') else ''), \
                         patch.object(rollout, 'git_show_bytes', return_value=sql), \
                         self.assertRaisesRegex(RuntimeError, 'explicit rollout'):
                        rollout.check_previous('earn-max', sample(), NEW, applied_migrations=good_ledger)

    def test_applied_drizzle_migrations_journal_and_snapshots_require_append_only_applied_sql(self):
        sql_path = 'web/apps/telegram/drizzle/0039_agent_feature.sql'
        journal_path = 'web/apps/telegram/drizzle/meta/_journal.json'
        snap_path = 'web/apps/telegram/drizzle/meta/0039_snapshot.json'
        sql_bytes = b'CREATE TABLE agent_feature (id int);\n'
        sql_hash = hashlib.sha256(sql_bytes).hexdigest()
        prev_journal = {'version': '7', 'dialect': 'postgresql', 'entries': [{'idx': 38, 'tag': '0038_prev'}]}
        curr_journal = {'version': '7', 'dialect': 'postgresql', 'entries': [
            {'idx': 38, 'tag': '0038_prev'},
            {'idx': 39, 'tag': '0039_agent_feature'},
        ]}
        diff = f'A\t{sql_path}\nM\t{journal_path}\nA\t{snap_path}'

        def make_blobs(prev_doc=prev_journal, curr_doc=curr_journal, sql=sql_bytes):
            def show(rev, path):
                if path == journal_path:
                    return json.dumps(prev_doc if rev == OLD else curr_doc).encode()
                if path == sql_path:
                    return sql
                raise subprocess.CalledProcessError(128, 'git')
            return show

        applied = {'yield': {}, 'timescale': {}, 'app': [sql_hash]}
        with patch.object(rollout, 'run', side_effect=lambda *a, **kw: diff if a[:2] == ('git', 'diff') else ''), \
             patch.object(rollout, 'git_show_bytes', side_effect=make_blobs()):
            self.assertFalse(rollout.check_previous('web', sample(), NEW, applied_migrations=applied))
            with self.assertRaisesRegex(RuntimeError, 'explicit rollout'):
                rollout.check_previous('web', sample(), NEW, applied_migrations={'yield': {}, 'timescale': {}, 'app': []})

        tampered_prev = {'version': '7', 'dialect': 'postgresql', 'entries': [
            {'idx': 38, 'tag': '0038_edited'},
            {'idx': 39, 'tag': '0039_agent_feature'},
        ]}
        tampered_meta = {'version': '8', 'dialect': 'postgresql', 'entries': curr_journal['entries']}
        for bad_curr in (prev_journal, tampered_prev, tampered_meta):
            with patch.object(rollout, 'run', side_effect=lambda *a, **kw: diff if a[:2] == ('git', 'diff') else ''), \
                 patch.object(rollout, 'git_show_bytes', side_effect=make_blobs(curr_doc=bad_curr)), \
                 self.assertRaisesRegex(RuntimeError, 'explicit rollout'):
                rollout.check_previous('web', sample(), NEW, applied_migrations=applied)

        unmatched_snap = f'A\t{sql_path}\nM\t{journal_path}\nA\tweb/apps/telegram/drizzle/meta/0040_snapshot.json'
        with patch.object(rollout, 'run', side_effect=lambda *a, **kw: unmatched_snap if a[:2] == ('git', 'diff') else ''), \
             patch.object(rollout, 'git_show_bytes', side_effect=make_blobs()), \
             self.assertRaisesRegex(RuntimeError, 'explicit rollout'):
            rollout.check_previous('web', sample(), NEW, applied_migrations=applied)

    def test_systemd_and_legacy_migrations_always_block_without_querying_ledgers(self):
        for diff in (
            'M\tdeploy/hetzner/systemd/loyal-web.service',
            'A\tweb/apps/web/src/lib/yield-optimization/migrations/0027_legacy.sql',
            'A\tmigrations/custom/0001_unknown.sql',
        ):
            loader = unittest.mock.Mock(return_value={'yield': {}, 'timescale': {}, 'app': []})
            with self.subTest(diff=diff), \
                 patch.object(rollout, 'run', side_effect=lambda *a, **kw: diff if a[:2] == ('git', 'diff') else ''), \
                 self.assertRaisesRegex(RuntimeError, 'explicit rollout'):
                rollout.check_previous('web', sample(), NEW, applied_migrations=loader)
            loader.assert_not_called()

    def test_rollout_fetches_migrations_once_and_passes_applied_flag_only_to_workers(self):
        path = 'migrations/yield/0153_example_fix.sql'
        sql = b'ALTER TABLE example ADD COLUMN ok boolean;\n'
        digest = hashlib.sha256(sql).hexdigest()
        for applied, expect_ok in (
            ({'yield': {'153': {'name': 'example_fix', 'checksum': digest}}, 'timescale': {}, 'app': []}, True),
            ({'yield': {}, 'timescale': {}, 'app': []}, False),
        ):
            with self.subTest(expect_ok=expect_ok):
                temp = tempfile.TemporaryDirectory()
                self.addCleanup(temp.cleanup)
                directory = Path(temp.name)
                services = ['backyard', 'earn-max', 'web', 'realtime']
                for binary in {rollout.BINARY[family] for family in services}:
                    (directory / binary).write_text('artifact')
                calls = []
                deployed = set()

                def fake_run(*args, **kwargs):
                    calls.append(args)
                    if args[:3] in (('git', 'rev-parse', 'HEAD'), ('git', 'rev-parse', 'origin/main')):
                        return NEW
                    if args[:2] == ('git', 'diff'):
                        return f'A\t{path}'
                    if args[:2] == ('bash', 'scripts/deploy-workers.sh'):
                        deployed.add(args[2])
                    return ''

                def fake_ssh(host, *args, **kwargs):
                    calls.append(('ssh', *args))
                    if args[0] == 'mktemp':
                        return '/tmp/loyal-rollout.TEST'
                    if args[0] == 'python3' and args[2] == 'migrations':
                        return json.dumps(applied)
                    if args[0] == 'python3' and args[2] == 'snapshot':
                        family = args[3]
                        data = sample(NEW if family in deployed else OLD)
                        data['family'] = family
                        return json.dumps(data)
                    if args[0] == 'systemd-run' and '/tmp/loyal-rollout.TEST/activate-realtime.sh' in args:
                        deployed.add('realtime')
                    return ''

                with patch.object(rollout, 'run', side_effect=fake_run), \
                     patch.object(rollout, 'ssh', side_effect=fake_ssh), \
                     patch.object(rollout, 'git_show_bytes', return_value=sql), \
                     patch.object(rollout, 'rollback') as rollback, \
                     patch.object(rollout, 'summary'), \
                     patch.dict(os.environ, {'LOYAL_DEPLOY_ARTIFACT_DIR': str(directory)}):
                    if expect_ok:
                        rollout.rollout(NEW, services=services)
                        self.assertEqual(deployed, set(services))
                        migration_calls = [c for c in calls if c[:2] == ('ssh', 'python3') and c[3] == 'migrations']
                        self.assertEqual(len(migration_calls), 1)
                        deploy_calls = [c for c in calls if c[:2] == ('bash', 'scripts/deploy-workers.sh')]
                        self.assertEqual(deploy_calls, [
                            ('bash', 'scripts/deploy-workers.sh', 'backyard', NEW, '--migrations-applied'),
                            ('bash', 'scripts/deploy-workers.sh', 'earn-max', NEW, '--migrations-applied'),
                            ('bash', 'scripts/deploy-workers.sh', 'web', NEW),
                        ])
                        rollback.assert_not_called()
                    else:
                        with self.assertRaisesRegex(RuntimeError, 'explicit rollout'):
                            rollout.rollout(NEW, services=services)
                        self.assertFalse(deployed)
                        rollback.assert_not_called()

    def exercise_ssh_user(self, remote_user, services, *, fail_watch=None, env_override=None):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        directory = Path(temp.name)
        for binary in {rollout.BINARY[family] for family in services}:
            (directory / binary).write_text('artifact')
        realtime_digest = hashlib.sha256(b'artifact').hexdigest()
        ssh_calls = []
        deploy_envs = []
        deployed = set()
        watch_calls = 0

        def fake_run(*args, **kwargs):
            nonlocal watch_calls
            if args[:3] == ('git', 'rev-parse', 'HEAD') or args[:3] == ('git', 'rev-parse', 'origin/main'):
                return NEW
            if args[:2] == ('git', 'diff'):
                return 'A\tmigrations/yield/0153_example_fix.sql'
            if args[:2] == ('bash', 'scripts/deploy-workers.sh'):
                deployed.add(args[2])
                deploy_envs.append((args[2], kwargs.get('env', {})))
                return ''
            if args[:2] == ('bash', '-c'):
                return 'amd64'
            if args[0] == 'ssh':
                tokens = shlex.split(args[-1])
                ssh_calls.append((tokens, kwargs.get('input')))
                if tokens == ['id', '-un']:
                    return remote_user
                if tokens == ['uname', '-m']:
                    return 'x86_64'
                if tokens[:2] == ['mktemp', '-d']:
                    return '/tmp/loyal-stage.TEST' if 'loyal-stage' in tokens[2] else '/tmp/loyal-rollout.TEST'
                if 'rollout-health.py' in ' '.join(tokens):
                    if 'migrations' in tokens:
                        return json.dumps({
                            'yield': {'153': {'name': 'example_fix', 'checksum': hashlib.sha256(b'SQL').hexdigest()}},
                            'timescale': {},
                            'app': [],
                        })
                    if 'snapshot' in tokens:
                        family = tokens[tokens.index('snapshot') + 1]
                        restoring = fail_watch == family and watch_calls > 0
                        data = sample(OLD if restoring else (NEW if family in deployed else OLD))
                        data['family'] = family
                        data['binary_sha256'] = realtime_digest if family == 'realtime' else data['binary_sha256']
                        return json.dumps(data)
                    if 'watch' in tokens:
                        watch_calls += 1
                        family = tokens[tokens.index('watch') + 1]
                        if family == fail_watch:
                            raise RuntimeError('watch failed')
                        return ''
                if 'activate-realtime' in tokens or any('activate-realtime.sh' in tok for tok in tokens):
                    if NEW in tokens:
                        deployed.add('realtime')
                    elif OLD in tokens:
                        deployed.discard('realtime')
                    return ''
                if 'activate' in tokens or any('/activate.sh' in tok for tok in tokens):
                    if OLD in tokens:
                        deployed.discard(services[0])
                    return ''
                return ''
            return ''

        env = {'LOYAL_DEPLOY_ARTIFACT_DIR': str(directory)}
        if env_override:
            env.update(env_override)
        with patch.object(rollout, 'run', side_effect=fake_run), \
             patch.object(rollout, 'git_show_bytes', return_value=b'SQL'), \
             patch.object(rollout, 'summary'), \
             patch.dict(os.environ, env):
            try:
                rollout.rollout(NEW, services=services)
                error = None
            except RuntimeError as caught:
                error = caught
        self.last_deploy_envs = deploy_envs
        return ssh_calls, realtime_digest, error

    def test_loyal_ci_routes_all_privileged_commands_through_ci_exec(self):
        ssh_calls, realtime_digest, error = self.exercise_ssh_user('loyal-ci', ['backyard', 'realtime'])
        self.assertIsNone(error)
        self.assertEqual([(fam, env.get('LOYAL_CI_EXEC')) for fam, env in self.last_deploy_envs], [('backyard', '1')])
        tokens_list = [tokens for tokens, _ in ssh_calls]
        ci_exec = '/usr/local/sbin/loyal-ci-exec'
        forbidden_direct = {'systemd-run', 'python3', 'rm', 'tee', 'cp', 'mkdir'}
        login_only = {'id', 'uname', 'mktemp', 'chmod'}
        for tokens in tokens_list:
            if tokens[0] in login_only:
                continue
            cmd = tokens[2:] if tokens[0] == 'env' else tokens
            self.assertEqual(cmd[:2], ['sudo', '-n'], f'expected sudo -n wrapper, got {tokens}')
            self.assertEqual(cmd[2], ci_exec, f'loyal-ci must only invoke loyal-ci-exec, got {tokens}')
            self.assertNotIn(cmd[2], forbidden_direct)
        self.assertIn(['sudo', '-n', ci_exec, 'rollout-health', '/tmp/loyal-rollout.TEST/rollout-health.py', 'migrations'], tokens_list)
        self.assertIn(['sudo', '-n', ci_exec, 'rollout-health', '/tmp/loyal-rollout.TEST/rollout-health.py', 'snapshot', 'backyard'], tokens_list)
        self.assertIn(['sudo', '-n', ci_exec, 'baseline-write', '/tmp/loyal-rollout.TEST/backyard.json'], tokens_list)
        baseline_inputs = [payload for tokens, payload in ssh_calls if tokens == ['sudo', '-n', ci_exec, 'baseline-write', '/tmp/loyal-rollout.TEST/backyard.json']]
        self.assertEqual(len(baseline_inputs), 1)
        self.assertEqual(json.loads(baseline_inputs[0])['family'], 'backyard')
        self.assertIn(['sudo', '-n', ci_exec, 'rollout-health', '/tmp/loyal-rollout.TEST/rollout-health.py', 'watch', 'backyard', '--sha', NEW, '--baseline', '/tmp/loyal-rollout.TEST/backyard.json'], tokens_list)
        self.assertIn(['sudo', '-n', ci_exec, 'stage-dir', '/tmp/loyal-stage.TEST', 'realtime', NEW], tokens_list)
        self.assertIn(['sudo', '-n', ci_exec, 'cleanup-stage', '/tmp/loyal-stage.TEST'], tokens_list)
        self.assertIn(['env', f'LOYAL_DEPLOY_EXPECTED_RELEASE={OLD}', 'sudo', '-n', ci_exec, 'activate-realtime', '/tmp/loyal-rollout.TEST/activate-realtime.sh', NEW, realtime_digest], tokens_list)
        self.assertIn(['sudo', '-n', ci_exec, 'cleanup-stage', '/tmp/loyal-rollout.TEST'], tokens_list)

    def test_loyal_ci_rollback_uses_activate_and_activate_realtime_via_ci_exec(self):
        ci_exec = '/usr/local/sbin/loyal-ci-exec'
        for family in ('backyard', 'realtime'):
            with self.subTest(family=family):
                ssh_calls, realtime_digest, error = self.exercise_ssh_user('loyal-ci', [family], fail_watch=family)
                self.assertIsNotNone(error)
                tokens_list = [tokens for tokens, _ in ssh_calls]
                if family == 'realtime':
                    self.assertIn([
                        'env', f'LOYAL_DEPLOY_EXPECTED_RELEASE={NEW}',
                        'sudo', '-n', ci_exec, 'activate-realtime',
                        '/tmp/loyal-rollout.TEST/activate-realtime.sh', OLD, realtime_digest,
                    ], tokens_list)
                else:
                    self.assertIn([
                        'env', f'LOYAL_DEPLOY_EXPECTED_RELEASE={NEW}',
                        'sudo', '-n', ci_exec, 'activate',
                        'backyard', OLD, 'c' * 64, 'running',
                    ], tokens_list)
                self.assertIn(['sudo', '-n', ci_exec, 'cleanup-stage', '/tmp/loyal-rollout.TEST'], tokens_list)

    def test_loyal_ci_exec_env_override_and_sanitized_health_error(self):
        ssh_calls, _, error = self.exercise_ssh_user('ubuntu', ['realtime'], env_override={'LOYAL_CI_EXEC': '1'})
        self.assertIsNone(error)
        self.assertTrue(any('/usr/local/sbin/loyal-ci-exec' in tokens for tokens, _ in ssh_calls))
        err = subprocess.CalledProcessError(1, 'ssh', output='noise\nROLLOUT BLOCKED: loyal-web.service restarted\nnoise')
        with patch.object(rollout, 'run', side_effect=err), self.assertRaises(RuntimeError) as caught:
            rollout.ssh('host', '/usr/local/sbin/loyal-ci-exec', 'rollout-health', '/tmp/loyal-rollout.TEST/rollout-health.py', 'snapshot', 'web')
        self.assertEqual(str(caught.exception), 'ROLLOUT BLOCKED: loyal-web.service restarted')

    def test_ubuntu_and_root_preserve_direct_sudo_and_direct_execution(self):
        for user, prefix in (('ubuntu', ['sudo', '-n']), ('root', [])):
            with self.subTest(user=user):
                ssh_calls, realtime_digest, error = self.exercise_ssh_user(user, ['realtime'], fail_watch='realtime')
                self.assertIsNotNone(error)
                tokens_list = [tokens for tokens, _ in ssh_calls]
                self.assertFalse(any('/usr/local/sbin/loyal-ci-exec' in tokens for tokens in tokens_list))
                self.assertIn([*prefix, 'python3', '/tmp/loyal-rollout.TEST/rollout-health.py', 'snapshot', 'realtime'], tokens_list)
                self.assertIn([*prefix, 'tee', '/tmp/loyal-rollout.TEST/realtime.json'], tokens_list)
                self.assertIn([*prefix, 'mkdir', '-p', '/opt/loyal/releases/realtime/' + NEW], tokens_list)
                self.assertIn([*prefix, 'cp', '/tmp/loyal-rollout.TEST/loyal-yield-realtime', '/opt/loyal/releases/realtime/' + NEW + '/loyal-yield-realtime'], tokens_list)
                self.assertIn([
                    *prefix, 'systemd-run', '--quiet', '--wait', '--pipe', '--collect',
                    f'--setenv=LOYAL_DEPLOY_EXPECTED_RELEASE={OLD}',
                    '/bin/bash', '/tmp/loyal-rollout.TEST/activate-realtime.sh', NEW, realtime_digest,
                ], tokens_list)
                self.assertIn([*prefix, 'rm', '-rf', '--', '/tmp/loyal-rollout.TEST'], tokens_list)


if __name__ == '__main__':
    unittest.main()
