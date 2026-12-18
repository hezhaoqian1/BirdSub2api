"""Exercise cutover guards offline, without real credentials or a migration directory."""
from importlib.util import module_from_spec, spec_from_file_location
from pathlib import Path
from unittest import TestCase, mock


def helpers():
    spec = spec_from_file_location('migration_lib', Path(__file__).with_name('lib.py'))
    lib = module_from_spec(spec)
    with mock.patch('os.makedirs'), mock.patch('os.path.exists', return_value=True), \
            mock.patch('builtins.open', mock.mock_open(read_data='{}')):
        spec.loader.exec_module(lib)
    return lib


class CutoverTests(TestCase):
    def setUp(self):
        self.lib = helpers()
        self.sha = 'a' * 40
        self.app = {'id': 'live', 'status': 'SUCCESS', 'meta': {'commitHash': self.sha},
                    'instances': [{'status': 'RUNNING'}] * 2}
        self.staged = dict(self.app, id='sleep')
        self.lib.load = mock.Mock(return_value={'services': {'gateway': {
            'replicas': {'region': {'numReplicas': 2}}, 'deployment': {'commit': self.sha[:12]}}}})
        self.lib.deployments = mock.Mock(side_effect=[ [self.app], [self.staged] ])
        self.lib.env_config = mock.Mock(return_value={'services': {'new': {'deploy': {
            'startCommand': self.lib.SLEEP_CMD}}}})
        self.lib.gql = mock.Mock()
        self.lib.log = mock.Mock()

    def test_pin_live_commit(self):
        self.assertEqual(self.lib.preflight_app('gateway', 'old', 'new'), (self.sha, 'live'))

    def test_incomplete_replicas(self):
        self.staged['instances'] = [{'status': 'RUNNING'}]
        with self.assertRaises(RuntimeError):
            self.lib.preflight_app('gateway', 'old', 'new')
        self.lib.gql.assert_not_called()

    def test_changed_revision(self):
        self.staged['meta'] = {'commitHash': 'b' * 40}
        with self.assertRaises(RuntimeError):
            self.lib.preflight_app('gateway', 'old', 'new')
        self.lib.gql.assert_not_called()

    def test_changed_deployment(self):
        with self.assertRaises(RuntimeError):
            self.lib.stop_app('old', 'gateway', expected_id='different')
        self.lib.gql.assert_not_called()

    def test_drain_all_instances(self):
        stopped = dict(self.app, status='REMOVED', instances=[{'status': 'REMOVED'}] * 2)
        self.lib.deployments.side_effect = [[self.app], [stopped, self.app], [stopped]]
        with mock.patch('time.sleep'):
            self.assertEqual(self.lib.stop_app('old', 'gateway', expected_id='live'), self.app)
        self.assertEqual(self.lib.deployments.call_count, 3)

    def test_launch_never_queries_disconnected_old_deployment(self):
        self.lib.deployments.side_effect = [[self.staged]]
        self.lib.commit_patch = mock.Mock()
        self.lib.ids = mock.Mock(return_value=('project', 'environment'))
        self.lib.gql.return_value = {'serviceInstanceDeployV2': 'started'}
        self.lib.wait_new_deployment = mock.Mock(return_value=dict(self.app, id='started'))
        result = self.lib.start_pinned_app('gateway', self.sha, 'new', {'startCommand': None})
        self.assertEqual(result['id'], 'started')
        self.lib.deployments.assert_called_once_with('new', 'new', 1)
        self.assertEqual(self.lib.gql.call_args.args[2]['sha'], self.sha)
