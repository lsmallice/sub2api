from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from cag_host import CAGHost


class CaptureSlotTests(unittest.TestCase):
    def test_launch_isolates_overlap_and_keeps_identity_on_port_reuse(self):
        with tempfile.TemporaryDirectory() as root:
            config = {
                'state_dir': root,
                'data': '/persistent/main-data',
                'ipv6': '/persistent/ipv6',
                'socket': '/run/sub2api-deploy/control.sock',
            }
            host = CAGHost(config)
            source_env = {
                'SUB2API_CAPTURE_INSTANCE': 'cag-main-18106',
                'DATABASE_DBNAME': 'existing-database',
            }
            captures = []

            def env_file(directory, values):
                captures.append(dict(values))
                return Path(directory) / 'runtime.private.env'

            with patch.object(host, 'env', return_value=source_env), \
                    patch.object(host, 'inspect', return_value={'HostConfig': {}}), \
                    patch.object(host, 'env_file', side_effect=env_file), \
                    patch.object(host, 'cmd') as command, \
                    patch.object(host, 'health', return_value=True):
                for port, background in [(18105, False), (18104, True), (18105, False)]:
                    host.launch('sha256:existing', '2.4.40', port, background, 'source', Path(root))

            self.assertEqual([v['SUB2API_CAPTURE_INSTANCE'] for v in captures],
                             ['cag-main-18105', 'cag-main-18104', 'cag-main-18105'])
            self.assertEqual(source_env['SUB2API_CAPTURE_INSTANCE'], 'cag-main-18106')
            self.assertEqual([v['SUB2API_DISABLE_BACKGROUND_JOBS'] for v in captures],
                             ['true', 'false', 'true'])
            for values in captures:
                self.assertEqual(values['DATABASE_DBNAME'], 'existing-database')
                self.assertEqual(values['DATABASE_MIGRATION_MODE'], 'validate')
                self.assertNotIn('REQUEST_CAPTURE_ENABLED', values)
            for call in command.call_args_list:
                self.assertIn('/persistent/main-data:/app/data:rw', call.args[0])


if __name__ == '__main__':
    unittest.main()
