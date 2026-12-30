#!/usr/bin/env python3
"""Offline unit tests for scripts/verify-loyal-host.sh and deploy/aws/cloudtrail-alarms.sh."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / 'scripts/verify-loyal-host.sh'
ALARMS_SCRIPT = ROOT / 'deploy/aws/cloudtrail-alarms.sh'

ACTIVE_KEY_ID = '11111111-1111-1111-1111-111111111111'
ACTIVE_KEY_ARN = f'arn:aws:kms:us-east-1:026852303320:key/{ACTIVE_KEY_ID}'
NEXT_KEY_ID = '22222222-2222-2222-2222-222222222222'
NEXT_KEY_ARN = f'arn:aws:kms:us-east-1:026852303320:key/{NEXT_KEY_ID}'
OLD_KEY_ID = '33333333-3333-3333-3333-333333333333'
OLD_KEY_ARN = f'arn:aws:kms:us-east-1:026852303320:key/{OLD_KEY_ID}'
BUCKET = 'loyal-pgbackrest-v2-026852303320'
MAIN_ROLE = 'loyal-main-pgbackrest'
MCP_ROLE = 'loyal-agent-mcp-ssm'


ACCESS_LOCATION = 'Location: https://rapid-morning-a388.cloudflareaccess.com/cdn-cgi/access/login/admin.askloyal.com?kid=x'


def baseline_state():
    return {
        'instances': [
            {
                'InstanceId': 'i-0main000000000001',
                'Tags': [{'Key': 'Name', 'Value': 'loyal-main'}],
                'PublicIpAddress': '198.51.100.10',
                'SecurityGroups': [{'GroupId': 'sg-main', 'GroupName': 'loyal-main-ssh'}],
                'NetworkInterfaces': [{'Association': {'PublicIp': '198.51.100.10'}}],
                'IamInstanceProfile': {
                    'Arn': f'arn:aws:iam::026852303320:instance-profile/{MAIN_ROLE}',
                },
            },
            {
                'InstanceId': 'i-0mcp0000000000002',
                'Tags': [{'Key': 'Name', 'Value': 'loyal-agent-mcp'}],
                'SecurityGroups': [{'GroupId': 'sg-mcp', 'GroupName': 'loyal-agent-mcp-ssh'}],
                'NetworkInterfaces': [{}],
                'IamInstanceProfile': {
                    'Arn': f'arn:aws:iam::026852303320:instance-profile/{MCP_ROLE}',
                },
            },
        ],
        'instance_profiles': {
            MAIN_ROLE: [{'RoleName': MAIN_ROLE}],
            MCP_ROLE: [{'RoleName': MCP_ROLE}],
        },
        'security_groups': {
            'sg-main': {
                'GroupId': 'sg-main',
                'GroupName': 'loyal-main-ssh',
                'IpPermissions': [
                    {'IpProtocol': 'udp', 'FromPort': 51820, 'ToPort': 51820, 'IpRanges': [{'CidrIp': '0.0.0.0/0'}]},
                    {'IpProtocol': 'tcp', 'FromPort': 443, 'ToPort': 443, 'IpRanges': [{'CidrIp': '0.0.0.0/0'}]},
                ],
            },
            'sg-mcp': {
                'GroupId': 'sg-mcp',
                'GroupName': 'loyal-agent-mcp-ssh',
                'IpPermissions': [],
            },
        },
        'roles': {
            MAIN_ROLE: {
                'inline': {
                    'pgbackrest-s3': {
                        'Version': '2012-10-17',
                        'Statement': [
                            {'Effect': 'Allow', 'Action': 's3:ListBucket', 'Resource': f'arn:aws:s3:::{BUCKET}'},
                            {'Effect': 'Allow', 'Action': ['s3:GetObject', 's3:PutObject'], 'Resource': f'arn:aws:s3:::{BUCKET}/*'},
                            {'Sid': 'LatestSymlinkOnly', 'Effect': 'Allow', 'Action': 's3:DeleteObject', 'Resource': f'arn:aws:s3:::{BUCKET}/loyal/backup/loyal/latest'},
                        ],
                    }
                },
                'attached': [
                    {'PolicyName': 'AmazonSSMManagedInstanceCore', 'PolicyArn': 'arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore'}
                ],
            },
            MCP_ROLE: {
                'inline': {
                    'agent-cosigner-kms': {
                        'Version': '2012-10-17',
                        'Statement': [
                            {'Effect': 'Allow', 'Action': ['kms:GetPublicKey', 'kms:Sign'], 'Resource': [ACTIVE_KEY_ARN]},
                        ],
                    }
                },
                'attached': [
                    {'PolicyName': 'AmazonSSMManagedInstanceCore', 'PolicyArn': 'arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore'}
                ],
            },
        },
        'kms_aliases': [
            {'AliasName': 'alias/agent-cosigner-active', 'TargetKeyId': ACTIVE_KEY_ID},
            {'AliasName': 'alias/agent-cosigner-next', 'TargetKeyId': NEXT_KEY_ID},
        ],
        'kms_keys': {
            ACTIVE_KEY_ID: {'KeyId': ACTIVE_KEY_ID, 'Arn': ACTIVE_KEY_ARN, 'KeyManager': 'CUSTOMER', 'KeyState': 'Enabled', 'KeyUsage': 'SIGN_VERIFY', 'Description': 'active'},
            NEXT_KEY_ID: {'KeyId': NEXT_KEY_ID, 'Arn': NEXT_KEY_ARN, 'KeyManager': 'CUSTOMER', 'KeyState': 'Disabled', 'KeyUsage': 'SIGN_VERIFY', 'Description': 'next standby'},
            OLD_KEY_ID: {'KeyId': OLD_KEY_ID, 'Arn': OLD_KEY_ARN, 'KeyManager': 'CUSTOMER', 'KeyState': 'PendingDeletion', 'KeyUsage': 'SIGN_VERIFY', 'Description': 'old compromised cosigner'},
        },
        's3': {
            'versioning': {'Status': 'Enabled'},
            'public_access_block': {
                'PublicAccessBlockConfiguration': {
                    'BlockPublicAcls': True,
                    'IgnorePublicAcls': True,
                    'BlockPublicPolicy': True,
                    'RestrictPublicBuckets': True,
                }
            },
            'object_lock': {
                'ObjectLockConfiguration': {
                    'ObjectLockEnabled': 'Enabled',
                    'Rule': {'DefaultRetention': {'Mode': 'GOVERNANCE', 'Days': 30}},
                }
            },
        },
        'host': {
            'permit_root_login': 'no',
            'failed_units': [],
            'stale_neon_files': [],
            'db_health': {
                'verdict': 'PASS',
                'observed_at': '2026-12-18T12:00:00+00:00',
                'age_seconds': 60.0,
            },
            'core_services': [
                {'unit': 'loyal-web.service', 'active': True, 'url': 'http://127.0.0.1:10080/readyz', 'http_status': 200},
                {'unit': 'loyal-admin.service', 'active': True, 'url': 'http://127.0.0.1:10081/readyz', 'http_status': 200},
                {'unit': 'loyal-stats.service', 'active': True, 'url': 'http://127.0.0.1:10082/readyz', 'http_status': 200},
                {'unit': 'loyal-telegram.service', 'active': True, 'url': 'http://127.0.0.1:10083/healthz', 'http_status': 200},
                {'unit': 'loyal-realtime.service', 'active': True, 'url': 'http://127.0.0.1:10000/readyz', 'http_status': 200},
            ],
            'agent_mcp_active': True,
            'agent_mcp_readyz_status': 200,
            'cloudflared_active': True,
        },
        'curl': {
            'https://observability.askloyal.com': {'status': 302, 'headers': []},
            'https://admin.askloyal.com': {'status': 302, 'headers': [ACCESS_LOCATION]},
            'https://admin-next.askloyal.com': {'status': 302, 'headers': [ACCESS_LOCATION]},
            'https://mcp.askloyal.com/readyz': {'status': 200, 'headers': []},
            'https://app.askloyal.com/api/smart-accounts/overview/base': {'status': 401, 'headers': []},
        },
        'admin_loopback': {'status': 303, 'headers': ['Location: /login?error=invalid']},
        'log_groups': ['loyal-audit'],
        'cloudwatch_logs': {
            'kms_sign': [
                {
                    'message': json.dumps({
                        'eventSource': 'kms.amazonaws.com',
                        'eventName': 'Sign',
                        'vpcEndpointId': 'vpce-0123456789abcdef0',
                        'userIdentity': {
                            'arn': f'arn:aws:sts::026852303320:assumed-role/{MCP_ROLE}/i-0mcp',
                            'sessionContext': {'sessionIssuer': {'userName': MCP_ROLE}},
                        },
                    })
                }
            ],
            's3_delete': [],
        },
    }


MOCK_AWS_PY = """#!/usr/bin/env python3
import json, os, sys

state = json.load(open(os.environ['MOCK_STATE_FILE']))
args = sys.argv[1:]
clean = []
seen_region = None
seen_profile = None
i = 0
while i < len(args):
    if args[i] == '--profile':
        seen_profile = args[i + 1]
        i += 2
    elif args[i] == '--region':
        seen_region = args[i + 1]
        i += 2
    elif args[i] == '--output':
        i += 2
    else:
        clean.append(args[i])
        i += 1

log_path = os.environ.get('MOCK_AWS_LOG')
if log_path:
    with open(log_path, 'a') as fh:
        fh.write(json.dumps({'profile': seen_profile, 'region': seen_region, 'args': clean}) + '\\n')

svc, op = clean[0], clean[1]
if svc == 'ec2' and op == 'describe-instances':
    print(json.dumps({'Reservations': [{'Instances': state['instances']}]}))
elif svc == 'ec2' and op == 'describe-security-groups':
    idx = clean.index('--group-ids') + 1
    ids = [a for a in clean[idx:] if not a.startswith('--')]
    print(json.dumps({'SecurityGroups': [state['security_groups'][gid] for gid in ids if gid in state['security_groups']]}))
elif svc == 'iam' and op == 'get-instance-profile':
    name = clean[clean.index('--instance-profile-name') + 1]
    if name not in state['instance_profiles']:
        sys.stderr.write(f'NoSuchEntity: {name}\\n')
        sys.exit(254)
    print(json.dumps({'InstanceProfile': {'InstanceProfileName': name, 'Roles': state['instance_profiles'][name]}}))
elif svc == 'iam' and op == 'list-role-policies':
    role = clean[clean.index('--role-name') + 1]
    print(json.dumps({'PolicyNames': list(state['roles'][role]['inline'].keys())}))
elif svc == 'iam' and op == 'get-role-policy':
    role = clean[clean.index('--role-name') + 1]
    pname = clean[clean.index('--policy-name') + 1]
    print(json.dumps({'PolicyDocument': state['roles'][role]['inline'][pname]}))
elif svc == 'iam' and op == 'list-attached-role-policies':
    role = clean[clean.index('--role-name') + 1]
    print(json.dumps({'AttachedPolicies': state['roles'][role]['attached']}))
elif svc == 'kms' and op == 'list-aliases':
    print(json.dumps({'Aliases': state['kms_aliases']}))
elif svc == 'kms' and op == 'list-keys':
    print(json.dumps({'Keys': [{'KeyId': kid} for kid in state['kms_keys']]}))
elif svc == 'kms' and op == 'describe-key':
    kid = clean[clean.index('--key-id') + 1]
    print(json.dumps({'KeyMetadata': state['kms_keys'][kid]}))
elif svc == 's3api' and op == 'get-bucket-versioning':
    print(json.dumps(state['s3']['versioning']))
elif svc == 's3api' and op == 'get-public-access-block':
    print(json.dumps(state['s3']['public_access_block']))
elif svc == 's3api' and op == 'get-object-lock-configuration':
    print(json.dumps(state['s3']['object_lock']))
elif svc == 'logs' and op == 'describe-log-groups':
    prefix = clean[clean.index('--log-group-name-prefix') + 1] if '--log-group-name-prefix' in clean else ''
    groups = [{'logGroupName': name} for name in state.get('log_groups', []) if name.startswith(prefix)]
    print(json.dumps({'logGroups': groups}))
elif svc == 'logs' and op == 'filter-log-events':
    lg = clean[clean.index('--log-group-name') + 1]
    if lg not in state.get('log_groups', []):
        sys.stderr.write(f'ResourceNotFoundException: {lg}\\n')
        sys.exit(254)
    fp = clean[clean.index('--filter-pattern') + 1] if '--filter-pattern' in clean else ''
    if 'kms.amazonaws.com' in fp:
        evs = state.get('cloudwatch_logs', {}).get('kms_sign', [])
    elif 's3.amazonaws.com' in fp:
        evs = state.get('cloudwatch_logs', {}).get('s3_delete', [])
    else:
        evs = []
    print(json.dumps({'events': evs}))
else:
    sys.stderr.write(f'unexpected aws call: {clean}\\n')
    sys.exit(99)
"""

MOCK_TEAM_SH = """#!/usr/bin/env python3
import json, os, sys

log_path = os.environ.get('MOCK_TEAM_LOG')
if log_path:
    with open(log_path, 'a') as fh:
        fh.write(json.dumps({
            'argv': sys.argv[1:],
            'LOYAL_AWS_PROFILE': os.environ.get('LOYAL_AWS_PROFILE'),
            'AWS_REGION': os.environ.get('AWS_REGION'),
        }) + '\\n')

state = json.load(open(os.environ['MOCK_STATE_FILE']))
if 'ssh' in sys.argv:
    with open(os.environ['MOCK_TEAM_LOG'] + '.stdin', 'w') as fh:
        fh.write(sys.stdin.read())
    entry = state['admin_loopback']
    print(f"HTTP/1.1 {entry['status']} Mock")
    for h in entry['headers']:
        print(h)
    print()
    sys.stdout.write(str(entry['status']))
    sys.exit(0)
print(json.dumps(state['host']))
"""

MOCK_CURL_PY = """#!/usr/bin/env python3
import json, os, sys

state = json.load(open(os.environ['MOCK_STATE_FILE']))
url = sys.argv[-1]
stdin_text = sys.stdin.read() if '-K' in sys.argv else ''

log_path = os.environ.get('MOCK_CURL_LOG')
if log_path:
    with open(log_path, 'a') as fh:
        fh.write(json.dumps({
            'argv': sys.argv[1:],
            'url': url,
            'stdin': stdin_text,
        }) + '\\n')

entry = state['curl'][url]
if isinstance(entry, int):
    status, headers = entry, []
else:
    status, headers = entry['status'], entry.get('headers', [])

if '-D' in sys.argv:
    sys.stdout.write(f'HTTP/1.1 {status} Mock\\r\\n')
    for h in headers:
        sys.stdout.write(f'{h}\\r\\n')
    sys.stdout.write('\\r\\n')

if '-w' in sys.argv:
    w_fmt = sys.argv[sys.argv.index('-w') + 1]
    sys.stdout.write(w_fmt.replace('%{http_code}', str(status)).replace('\\n', '\\n'))
else:
    sys.stdout.write(str(status))
"""


class VerifyLoyalHostTest(unittest.TestCase):
    def run_verifier(self, state, host='loyal-main', region='us-east-1', profile='loyal-team',
                     old_jwt=None, old_admin=None, admin_user=None, extra_args=None):
        with tempfile.TemporaryDirectory() as tmp:
            tdir = Path(tmp)
            state_file = tdir / 'state.json'
            state_file.write_text(json.dumps(state))
            aws_log = tdir / 'aws.log'
            team_log = tdir / 'team.log'
            curl_log = tdir / 'curl.log'

            aws_bin = tdir / 'aws'
            aws_bin.write_text(MOCK_AWS_PY)
            aws_bin.chmod(0o755)

            team_bin = tdir / 'team.sh'
            team_bin.write_text(MOCK_TEAM_SH)
            team_bin.chmod(0o755)

            curl_bin = tdir / 'curl'
            curl_bin.write_text(MOCK_CURL_PY)
            curl_bin.chmod(0o755)

            cmd = ['bash', str(SCRIPT)]
            if host is not None:
                cmd.extend(['--host', host])
            if profile is not None:
                cmd.extend(['--profile', profile])
            if region is not None:
                cmd.extend(['--region', region])
            cmd.extend(['--since-utc', '2026-12-18T00:00:00Z'])
            if old_jwt is not None:
                jf = tdir / 'old.jwt'
                jf.write_text(old_jwt)
                cmd.extend(['--old-jwt-file', str(jf)])
            if old_admin is not None:
                af = tdir / 'old.pass'
                af.write_text(old_admin)
                cmd.extend(['--old-admin-pass-file', str(af)])
            if admin_user is not None:
                cmd.extend(['--admin-user', admin_user])
            if extra_args:
                cmd.extend(extra_args)

            env = os.environ.copy()
            env.update({
                'MOCK_STATE_FILE': str(state_file),
                'MOCK_AWS_LOG': str(aws_log),
                'MOCK_TEAM_LOG': str(team_log),
                'MOCK_CURL_LOG': str(curl_log),
                'VERIFY_AWS_BIN': str(aws_bin),
                'VERIFY_TEAM_SH': str(team_bin),
                'VERIFY_CURL_BIN': str(curl_bin),
            })
            proc = subprocess.run(cmd, env=env, capture_output=True, text=True)
            receipt = json.loads(proc.stdout)
            checks = {c['name']: c for c in receipt.get('checks', [])}
            team_stdin = Path(f'{team_log}.stdin')
            logs = {
                'team_stdin': team_stdin.read_text() if team_stdin.exists() else '',
                'aws': [json.loads(l) for l in aws_log.read_text().splitlines() if l.strip()] if aws_log.exists() else [],
                'team': [json.loads(l) for l in team_log.read_text().splitlines() if l.strip()] if team_log.exists() else [],
                'curl': [json.loads(l) for l in curl_log.read_text().splitlines() if l.strip()] if curl_log.exists() else [],
            }
            return proc.returncode, receipt, checks, proc.stdout + proc.stderr, logs

    def assert_fails_check(self, state, expected_check, host='loyal-main', **kwargs):
        rc, receipt, checks, combined, _ = self.run_verifier(state, host=host, **kwargs)
        self.assertNotEqual(rc, 0)
        self.assertEqual(receipt['verdict'], 'FAIL')
        self.assertEqual(checks[expected_check]['status'], 'FAIL', f'expected {expected_check} to fail, got {checks}')
        return rc, receipt, checks, combined

    def test_all_pass_loyal_main_and_secrets_never_logged_and_headers_exact(self):
        jwt_secret = 'eyJhbGciOiJIUzI1NiJ9.SUPER_SECRET_OLD_JWT_PAYLOAD.sig'
        admin_secret = 'SUPER_SECRET_OLD_ADMIN_PASSWORD'
        rc, receipt, checks, combined, logs = self.run_verifier(
            baseline_state(), host='loyal-main', region='us-west-2', profile='custom-prof',
            old_jwt=jwt_secret, old_admin=admin_secret, admin_user='opsadmin',
        )
        self.assertEqual(rc, 0, combined)
        self.assertEqual(receipt['verdict'], 'PASS')
        self.assertEqual(receipt['host'], 'loyal-main')
        self.assertEqual(len(checks), 7)
        for name, item in checks.items():
            self.assertEqual(item['status'], 'PASS', f'{name} failed: {item}')
        self.assertNotIn(jwt_secret, combined)
        self.assertNotIn(admin_secret, combined)

        # Verify profile + region forwarded to team.sh and all aws calls
        self.assertEqual(len(logs['team']), 2)
        self.assertTrue(all(
            call['LOYAL_AWS_PROFILE'] == 'custom-prof' and call['AWS_REGION'] == 'us-west-2' for call in logs['team']
        ))
        self.assertTrue(all(call['region'] == 'us-west-2' and call['profile'] == 'custom-prof' for call in logs['aws']))

        # Verify exact Cookie + POST /auth/login probes
        curl_by_url = {c['url']: c for c in logs['curl']}
        jwt_call = curl_by_url['https://app.askloyal.com/api/smart-accounts/overview/base']
        self.assertIn(f'Cookie: loyal_wallet_session={jwt_secret}', jwt_call['stdin'])
        self.assertNotIn('Authorization:', jwt_call['stdin'])

        admin_call = next(call for call in logs['team'] if 'ssh' in call['argv'])
        self.assertEqual(admin_call['argv'][:3], ['--box', 'loyal-main', 'ssh'])
        self.assertIn('http://127.0.0.1:10081/auth/login', admin_call['argv'][-1])
        self.assertNotIn(admin_secret, ' '.join(admin_call['argv']))
        self.assertIn('Host: admin.askloyal.com', logs['team_stdin'])
        self.assertIn('Origin: https://admin.askloyal.com', logs['team_stdin'])
        self.assertIn('login=opsadmin', logs['team_stdin'])
        self.assertIn(f'password={admin_secret}', logs['team_stdin'])

    def test_remote_cmd_compiles_and_runs_cleanly_in_bin_sh(self):
        rc, _, _, combined, logs = self.run_verifier(baseline_state(), host='loyal-main')
        self.assertEqual(rc, 0, combined)
        remote_cmd = logs['team'][0]['argv'][-1]
        proc = subprocess.run(['sh', '-c', remote_cmd], capture_output=True, text=True)
        self.assertEqual(proc.returncode, 0, f'sh -c failed: {proc.stderr}\ncmd={remote_cmd}')
        self.assertNotIn('SyntaxError', proc.stderr)
        payload = json.loads(proc.stdout.strip().splitlines()[-1])
        self.assertEqual(payload['host'], 'loyal-main')

    def test_remote_probe_is_strictly_read_only(self):
        src = SCRIPT.read_text()
        self.assertNotIn('rollout-health.py', src)
        self.assertNotIn('/usr/local/sbin/loyal-db-health-check', src)
        self.assertIn('/var/lib/loyal-db-health/latest.json', src)

    def test_all_pass_loyal_agent_mcp(self):
        rc, receipt, checks, combined, _ = self.run_verifier(baseline_state(), host='loyal-agent-mcp')
        self.assertEqual(rc, 0, combined)
        self.assertEqual(receipt['verdict'], 'PASS')
        self.assertEqual(receipt['host'], 'loyal-agent-mcp')
        self.assertIn('mcp /readyz 200', checks['edge_access']['detail'])

    def test_fail_open_tcp_22(self):
        st = baseline_state()
        st['security_groups']['sg-main']['IpPermissions'].append(
            {'IpProtocol': 'tcp', 'FromPort': 22, 'ToPort': 22, 'IpRanges': [{'CidrIp': '0.0.0.0/0'}]}
        )
        self.assert_fails_check(st, 'sg_no_public_ssh')

    def test_fail_agent_mcp_public_ip(self):
        st = baseline_state()
        st['instances'][1]['PublicIpAddress'] = '203.0.113.5'
        self.assert_fails_check(st, 'sg_no_public_ssh', host='loyal-agent-mcp')

    def test_fail_agent_mcp_inbound_sg_rule(self):
        st = baseline_state()
        st['security_groups']['sg-mcp']['IpPermissions'].append(
            {'IpProtocol': 'tcp', 'FromPort': 10085, 'ToPort': 10085, 'IpRanges': [{'CidrIp': '10.0.0.0/8'}]}
        )
        self.assert_fails_check(st, 'sg_no_public_ssh', host='loyal-agent-mcp')

    def test_dynamic_role_resolution_from_iam_instance_profile(self):
        st = baseline_state()
        custom_role = 'loyal-agent-mcp-custom-role'
        st['instances'][1]['IamInstanceProfile']['Arn'] = 'arn:aws:iam::026852303320:instance-profile/custom-mcp-prof'
        st['instance_profiles']['custom-mcp-prof'] = [{'RoleName': custom_role}]
        st['roles'][custom_role] = st['roles'].pop(MCP_ROLE)
        st['cloudwatch_logs']['kms_sign'] = [{
            'message': json.dumps({
                'eventSource': 'kms.amazonaws.com',
                'eventName': 'Sign',
                'vpcEndpointId': 'vpce-0123456789abcdef0',
                'userIdentity': {
                    'arn': f'arn:aws:sts::026852303320:assumed-role/{custom_role}/i-0mcp',
                    'sessionContext': {'sessionIssuer': {'userName': custom_role}},
                },
            })
        }]
        rc, receipt, _, combined, _ = self.run_verifier(st, host='loyal-agent-mcp')
        self.assertEqual(rc, 0, combined)
        self.assertEqual(receipt['verdict'], 'PASS')

    def test_fail_missing_iam_instance_profile(self):
        st = baseline_state()
        del st['instances'][1]['IamInstanceProfile']
        self.assert_fails_check(st, 'iam_least_privilege', host='loyal-agent-mcp')

    def test_fail_s3_delete_object_present(self):
        for bad_stmt in (
            {'Effect': 'Allow', 'Action': 's3:DeleteObject', 'Resource': f'arn:aws:s3:::{BUCKET}/*'},
            {'Effect': 'Allow', 'Action': 's3:DeleteObject', 'Resource': f'arn:aws:s3:::{BUCKET}/loyal/backup/loyal/*'},
            {'Effect': 'Allow', 'Action': 's3:DeleteObject', 'Resource': f'arn:aws:s3:::{BUCKET}/loyal/backup.info'},
            {'Effect': 'Allow', 'Action': 's3:DeleteObject', 'Resource': [f'arn:aws:s3:::{BUCKET}/loyal/backup/loyal/latest', f'arn:aws:s3:::{BUCKET}/loyal/backup.info']},
            {'Effect': 'Allow', 'Action': 's3:DeleteObjectVersion', 'Resource': f'arn:aws:s3:::{BUCKET}/loyal/backup/loyal/latest'},
            {'Effect': 'Allow', 'Action': 's3:DeleteObjects', 'Resource': f'arn:aws:s3:::{BUCKET}/loyal/backup/loyal/latest'},
            {'Effect': 'Allow', 'Action': 's3:DeleteObject*', 'Resource': f'arn:aws:s3:::{BUCKET}/loyal/backup/loyal/latest'},
            {'Effect': 'Allow', 'Action': 's3:DeleteObject', 'NotResource': f'arn:aws:s3:::{BUCKET}/loyal/backup.info'},
        ):
            with self.subTest(stmt=bad_stmt):
                st = baseline_state()
                st['roles'][MAIN_ROLE]['inline']['pgbackrest-s3']['Statement'].append(bad_stmt)
                self.assert_fails_check(st, 'iam_least_privilege')

    def test_fail_kms_on_loyal_main(self):
        st = baseline_state()
        st['roles'][MAIN_ROLE]['inline']['pgbackrest-s3']['Statement'].append(
            {'Effect': 'Allow', 'Action': 'kms:Sign', 'Resource': ACTIVE_KEY_ARN}
        )
        self.assert_fails_check(st, 'iam_least_privilege')

    def test_fail_next_kms_key_in_iam(self):
        st = baseline_state()
        st['roles'][MCP_ROLE]['inline']['agent-cosigner-kms']['Statement'][0]['Resource'].append(NEXT_KEY_ARN)
        self.assert_fails_check(st, 'iam_least_privilege')

    def test_fail_kms_wildcards_on_agent_mcp(self):
        for bad_action in ('kms:*', 'kms:Sign*', 'kms:Decrypt'):
            with self.subTest(action=bad_action):
                st = baseline_state()
                st['roles'][MCP_ROLE]['inline']['agent-cosigner-kms']['Statement'][0]['Action'] = [bad_action, 'kms:Sign']
                self.assert_fails_check(st, 'iam_least_privilege')

    def test_fail_kms_get_public_key_wildcard_resource(self):
        st = baseline_state()
        st['roles'][MCP_ROLE]['inline']['agent-cosigner-kms']['Statement'] = [
            {'Effect': 'Allow', 'Action': 'kms:Sign', 'Resource': ACTIVE_KEY_ARN},
            {'Effect': 'Allow', 'Action': 'kms:GetPublicKey', 'Resource': '*'},
        ]
        self.assert_fails_check(st, 'iam_least_privilege')

    def test_fail_s3_on_agent_mcp(self):
        st = baseline_state()
        st['roles'][MCP_ROLE]['inline']['agent-cosigner-kms']['Statement'].append(
            {'Effect': 'Allow', 'Action': 's3:GetObject', 'Resource': '*'}
        )
        self.assert_fails_check(st, 'iam_least_privilege')

    def test_fail_old_compromised_kms_key_enabled(self):
        st = baseline_state()
        st['kms_keys'][OLD_KEY_ID]['KeyState'] = 'Enabled'
        self.assert_fails_check(st, 'iam_least_privilege')

    def test_fail_s3_object_lock_missing(self):
        st = baseline_state()
        st['s3']['object_lock']['ObjectLockConfiguration']['ObjectLockEnabled'] = 'Disabled'
        self.assert_fails_check(st, 's3_backup_object_lock')

    def test_fail_s3_object_lock_missing_default_retention(self):
        st = baseline_state()
        del st['s3']['object_lock']['ObjectLockConfiguration']['Rule']
        self.assert_fails_check(st, 's3_backup_object_lock')

        st2 = baseline_state()
        st2['s3']['object_lock']['ObjectLockConfiguration']['Rule']['DefaultRetention']['Days'] = 0
        self.assert_fails_check(st2, 's3_backup_object_lock')

    def test_fail_raw_200_on_observability(self):
        st = baseline_state()
        st['curl']['https://observability.askloyal.com'] = {'status': 200, 'headers': []}
        self.assert_fails_check(st, 'edge_access')

    def test_fail_admin_host_without_access(self):
        for url in ('https://admin.askloyal.com', 'https://admin-next.askloyal.com'):
            st = baseline_state()
            st['curl'][url] = {'status': 302, 'headers': [f'Location: {url}/login?next=%2F']}
            self.assert_fails_check(st, 'edge_access')

    def test_fail_old_admin_pass_never_checked(self):
        for status, headers in ((302, [ACCESS_LOCATION]), (403, []), (429, ['Retry-After: 300'])):
            st = baseline_state()
            st['admin_loopback'] = {'status': status, 'headers': headers}
            self.assert_fails_check(st, 'negative_old_creds', old_admin='LEAK_CHECK_ADMIN_PASS')

    def test_fail_mcp_readyz_non_200(self):
        st = baseline_state()
        st['curl']['https://mcp.askloyal.com/readyz'] = {'status': 503, 'headers': []}
        self.assert_fails_check(st, 'edge_access', host='loyal-agent-mcp')

    def test_fail_old_jwt_returning_200(self):
        jwt_secret = 'eyJhbGciOiJIUzI1NiJ9.LEAK_CHECK_JWT.sig'
        st = baseline_state()
        st['curl']['https://app.askloyal.com/api/smart-accounts/overview/base'] = {'status': 200, 'headers': []}
        _, _, _, combined = self.assert_fails_check(st, 'negative_old_creds', old_jwt=jwt_secret)
        self.assertNotIn(jwt_secret, combined)

    def test_fail_old_admin_pass_returning_200_or_session_cookie(self):
        admin_secret = 'LEAK_CHECK_ADMIN_PASS'
        st = baseline_state()
        st['admin_loopback'] = {'status': 200, 'headers': []}
        _, _, _, combined = self.assert_fails_check(st, 'negative_old_creds', old_admin=admin_secret)
        self.assertNotIn(admin_secret, combined)

        st_cookie = baseline_state()
        st_cookie['admin_loopback'] = {
            'status': 303,
            'headers': [
                'Location: /login?error=invalid',
                'Set-Cookie: loyal_admin_session=forged-or-live-cookie; Path=/; HttpOnly',
            ],
        }
        self.assert_fails_check(st_cookie, 'negative_old_creds', old_admin=admin_secret)

        st_earn = baseline_state()
        st_earn['admin_loopback'] = {
            'status': 303,
            'headers': ['Location: /earn'],
        }
        self.assert_fails_check(st_earn, 'negative_old_creds', old_admin=admin_secret)

    def test_fail_permit_root_login_yes(self):
        st = baseline_state()
        st['host']['permit_root_login'] = 'yes'
        self.assert_fails_check(st, 'host_health')

    def test_fail_failed_systemd_unit(self):
        st = baseline_state()
        st['host']['failed_units'] = ['loyal-web.service']
        self.assert_fails_check(st, 'host_health')

    def test_fail_stale_neon_file(self):
        st = baseline_state()
        st['host']['stale_neon_files'] = ['/etc/credstore.encrypted/loyal-web-app-db.a347']
        self.assert_fails_check(st, 'host_health')

    def test_fail_db_health_check_fail_or_stale(self):
        st = baseline_state()
        st['host']['db_health'] = {'verdict': 'FAIL', 'observed_at': '2026-12-18T12:00:00+00:00', 'age_seconds': 60.0}
        self.assert_fails_check(st, 'host_health', host='loyal-main')

        st_stale = baseline_state()
        st_stale['host']['db_health'] = {'verdict': 'PASS', 'observed_at': '2026-12-10T00:00:00+00:00', 'age_seconds': 999999.0}
        self.assert_fails_check(st_stale, 'host_health', host='loyal-main')

    def test_fail_core_service_inactive_or_unhealthy(self):
        st = baseline_state()
        st['host']['core_services'][0]['http_status'] = 503
        self.assert_fails_check(st, 'host_health', host='loyal-main')

        st_mcp = baseline_state()
        st_mcp['host']['agent_mcp_readyz_status'] = 502
        self.assert_fails_check(st_mcp, 'host_health', host='loyal-agent-mcp')

        st_cf = baseline_state()
        st_cf['host']['cloudflared_active'] = False
        self.assert_fails_check(st_cf, 'host_health', host='loyal-agent-mcp')

    def test_fail_cloudtrail_missing_log_group(self):
        st = baseline_state()
        st['log_groups'] = []
        self.assert_fails_check(st, 'cloudtrail_clean')

    def test_fail_cloudtrail_unauthorized_kms_sign(self):
        st = baseline_state()
        st['cloudwatch_logs']['kms_sign'].append({
            'message': json.dumps({
                'eventSource': 'kms.amazonaws.com',
                'eventName': 'Sign',
                'vpcEndpointId': '',
                'userIdentity': {'arn': 'arn:aws:iam::026852303320:user/attacker'},
            })
        })
        self.assert_fails_check(st, 'cloudtrail_clean')

    def test_pass_cloudtrail_backup_delete_latest_key_only(self):
        st = baseline_state()
        st['cloudwatch_logs']['s3_delete'].append({
            'message': json.dumps({
                'eventSource': 's3.amazonaws.com',
                'eventName': 'DeleteObject',
                'requestParameters': {'bucketName': BUCKET, 'key': 'loyal/backup/loyal/latest'},
                'resources': [{'ARN': f'arn:aws:s3:::{BUCKET}/loyal/backup/loyal/latest'}],
            })
        })
        rc, receipt, _, combined, _ = self.run_verifier(st, host='loyal-main')
        self.assertEqual(rc, 0, combined)
        self.assertEqual(receipt['verdict'], 'PASS')

    def test_fail_cloudtrail_backup_delete_via_cloudwatch_logs(self):
        for bad_event in (
            {
                'eventSource': 's3.amazonaws.com',
                'eventName': 'DeleteObject',
                'requestParameters': {'bucketName': BUCKET, 'key': 'loyal/backup.info'},
                'resources': [{'ARN': f'arn:aws:s3:::{BUCKET}/loyal/backup.info'}],
            },
            {
                'eventSource': 's3.amazonaws.com',
                'eventName': 'DeleteObject',
                'requestParameters': {'bucketName': BUCKET, 'key': 'loyal/backup/loyal/latest', 'versionId': 'v1'},
                'resources': [{'ARN': f'arn:aws:s3:::{BUCKET}/loyal/backup/loyal/latest'}],
            },
            {
                'eventSource': 's3.amazonaws.com',
                'eventName': 'DeleteObjectVersion',
                'requestParameters': {'bucketName': BUCKET, 'key': 'loyal/backup/loyal/latest'},
                'resources': [{'ARN': f'arn:aws:s3:::{BUCKET}/loyal/backup/loyal/latest'}],
            },
            {
                'eventSource': 's3.amazonaws.com',
                'eventName': 'DeleteObjects',
                'requestParameters': {'bucketName': BUCKET},
            },
            {
                'eventSource': 's3.amazonaws.com',
                'eventName': 'DeleteObject',
                'requestParameters': {'bucketName': BUCKET},
            },
        ):
            with self.subTest(event=bad_event):
                st = baseline_state()
                st['cloudwatch_logs']['s3_delete'].append({'message': json.dumps(bad_event)})
                self.assert_fails_check(st, 'cloudtrail_clean')

    def test_invalid_args_emit_json_and_exit_2(self):
        cases = [
            ['--host', 'unknown-box'],
            ['--unknown-flag'],
            [],
            ['--host', 'loyal-main', '--since-utc', 'not-a-timestamp'],
        ]
        for argv in cases:
            with self.subTest(argv=argv):
                proc = subprocess.run(['bash', str(SCRIPT), *argv], capture_output=True, text=True)
                self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
                receipt = json.loads(proc.stdout)
                self.assertEqual(receipt['verdict'], 'FAIL')
                self.assertTrue(receipt.get('error'))


class CloudTrailAlarmsTest(unittest.TestCase):
    def test_idempotent_with_aws_float_json(self):
        mock_aws = """#!/usr/bin/env python3
import json, os, sys

args = sys.argv[1:]
clean = []
i = 0
while i < len(args):
    if args[i] in ('--profile', '--region', '--output'):
        i += 2
    else:
        clean.append(args[i])
        i += 1

log_path = os.environ['MOCK_ALARMS_LOG']
with open(log_path, 'a') as fh:
    fh.write(json.dumps(clean) + '\\n')

svc, op = clean[0], clean[1]
if svc == 'sts' and op == 'get-caller-identity':
    print(json.dumps({'Account': '026852303320'}))
elif svc == 'logs' and op == 'describe-log-groups':
    print(json.dumps({'logGroups': [{'logGroupName': 'loyal-audit'}]}))
elif svc == 'logs' and op == 'describe-metric-filters':
    fn = clean[clean.index('--filter-name-prefix') + 1]
    desired = json.load(open(os.environ['MOCK_FILTERS_FILE']))
    if fn in desired:
        f = desired[fn]
        print(json.dumps({'metricFilters': [{
            'filterName': fn,
            'filterPattern': f['filterPattern'],
            'metricTransformations': [{
                'metricName': f['metricName'],
                'metricNamespace': 'Loyal/Security/CloudTrail',
                'metricValue': '1',
                'defaultValue': 0.0,
            }],
        }]}))
    else:
        print(json.dumps({'metricFilters': []}))
elif svc == 'cloudwatch' and op == 'describe-alarms':
    an = clean[clean.index('--alarm-names') + 1]
    alarms = json.load(open(os.environ['MOCK_ALARMS_FILE']))
    if an in alarms:
        print(json.dumps({'MetricAlarms': [{
            'AlarmName': an,
            'MetricName': alarms[an],
            'Namespace': 'Loyal/Security/CloudTrail',
            'Statistic': 'Sum',
            'Period': 300,
            'EvaluationPeriods': 1,
            'DatapointsToAlarm': 1,
            'Threshold': 1.0,
            'ComparisonOperator': 'GreaterThanOrEqualToThreshold',
            'TreatMissingData': 'notBreaching',
            'AlarmActions': [],
        }]}))
    else:
        print(json.dumps({'MetricAlarms': []}))
else:
    sys.stderr.write(f'unexpected mutating or unknown call: {clean}\\n')
    sys.exit(99)
"""
        with tempfile.TemporaryDirectory() as tmp:
            tdir = Path(tmp)
            offline_aws = tdir / 'aws'
            offline_aws.write_text('#!/usr/bin/env bash\necho "no session" >&2\nexit 1\n')
            offline_aws.chmod(0o755)
            offline_env = {**os.environ, 'PATH': f"{tdir}:{os.environ['PATH']}"}

            # First extract exact patterns emitted by --dry-run offline
            dry = subprocess.run(
                ['bash', str(ALARMS_SCRIPT), '--dry-run', '--kms-vpce-id', 'vpce-0abc123def'],
                env=offline_env,
                capture_output=True, text=True,
            )
            self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
            self.assertIn('loyal-agent-mcp-ssm', dry.stdout)
            self.assertNotIn('vpce-*', dry.stdout)
            self.assertIn('vpce-0abc123def', dry.stdout)
            self.assertIn('ModifySecurityGroupRulesRequest', dry.stdout)

            # Verify live mock convergence with float 1.0 / 0.0
            # Parse patterns from offline dry-run via shlex
            import shlex
            filters = {}
            alarms = {}
            for line in dry.stdout.splitlines():
                line = line.strip()
                if line.startswith('aws '):
                    tokens = shlex.split(line)
                    if 'put-metric-filter' in tokens:
                        fn = tokens[tokens.index('--filter-name') + 1]
                        fp = tokens[tokens.index('--filter-pattern') + 1]
                        tx = tokens[tokens.index('--metric-transformations') + 1]
                        mn = dict(p.split('=', 1) for p in tx.split(','))['metricName']
                        self.assertLessEqual(len(fp), 1024, f'{fn} filter pattern too long: {len(fp)}')
                        filters[fn] = {'filterPattern': fp, 'metricName': mn}
                    elif 'put-metric-alarm' in tokens:
                        an = tokens[tokens.index('--alarm-name') + 1]
                        mn = tokens[tokens.index('--metric-name') + 1]
                        alarms[an] = mn

            self.assertIn('<= 22', filters['loyal-audit-sg-public-ssh']['filterPattern'])
            self.assertIn('>= 22', filters['loyal-audit-sg-public-ssh']['filterPattern'])
            self.assertIn('<= 22', filters['loyal-audit-sg-modify-public-ssh']['filterPattern'])
            self.assertIn('>= 22', filters['loyal-audit-sg-modify-public-ssh']['filterPattern'])
            self.assertIn('ModifySecurityGroupRulesRequest', filters['loyal-audit-sg-modify-public-ssh']['filterPattern'])
            s3_del_pattern = filters['loyal-audit-backup-s3-delete']['filterPattern']
            self.assertIn('loyal/backup/loyal/latest', s3_del_pattern)
            self.assertIn('DeleteObjectVersion', s3_del_pattern)
            self.assertIn('DeleteObjects', s3_del_pattern)
            self.assertIn('versionId = "*"', s3_del_pattern)

            filters_file = tdir / 'filters.json'
            filters_file.write_text(json.dumps(filters))
            alarms_file = tdir / 'alarms.json'
            alarms_file.write_text(json.dumps(alarms))
            log_file = tdir / 'calls.log'

            aws_bin = tdir / 'aws'
            aws_bin.write_text(mock_aws)
            aws_bin.chmod(0o755)

            env = os.environ.copy()
            env.update({
                'PATH': f"{tdir}:{os.environ['PATH']}",
                'MOCK_FILTERS_FILE': str(filters_file),
                'MOCK_ALARMS_FILE': str(alarms_file),
                'MOCK_ALARMS_LOG': str(log_file),
            })
            res = subprocess.run(
                ['bash', str(ALARMS_SCRIPT), '--kms-vpce-id', 'vpce-0abc123def'],
                env=env, capture_output=True, text=True,
            )
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            self.assertIn('loyal-audit: 0 change(s)', res.stdout)
            calls = [json.loads(l) for l in log_file.read_text().splitlines() if l.strip()]
            self.assertFalse(any(c[1].startswith('put-') for c in calls), calls)


if __name__ == '__main__':
    unittest.main()
