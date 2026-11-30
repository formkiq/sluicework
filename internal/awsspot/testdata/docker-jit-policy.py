"""Synthetic wire-shape tests. Never load a real grant or contact GitHub."""
import base64
import json
from pathlib import Path
import runpy
import sys
import unittest

decode = runpy.run_path(sys.argv.pop(1))['decode_jit']
NAME = 'sluicework-spot-example'


def envelope(settings):
    if not isinstance(settings, bytes):
        settings = json.dumps(settings).encode()
    return {'.runner': base64.b64encode(settings).decode(),
            '.credentials': base64.b64encode(b'synthetic-opaque-credentials').decode(),
            '.credentials_rsaparams': base64.b64encode(b'synthetic-opaque-rsa-parameters').decode()}


def encode(files):
    return base64.b64encode(json.dumps(files).encode()).decode()


class JITPolicyTests(unittest.TestCase):
    def settings(self):
        # The field names match pinned RunnerSettings; string booleans model
        # the reported JIT wire format. Every value here is synthetic.
        return json.loads(Path(__file__).with_name('runner-settings-jit.example.json').read_text())

    def test_authentic_wire_shape_preserves_identity_and_one_job(self):
        original = self.settings()
        files = envelope(original)
        decoded = decode(encode(files), NAME)
        settings = json.loads(decoded['.runner'])
        self.assertIs(settings['Ephemeral'], True)
        self.assertIs(settings['DisableUpdate'], True)
        self.assertEqual(settings['AgentName'], NAME)
        self.assertEqual(settings['WorkFolder'], '/home/runner/work')
        for key in ('AgentId', 'PoolId', 'ServerUrl', 'GitHubUrl'):
            self.assertEqual(settings[key], original[key])
        for key in ('.credentials', '.credentials_rsaparams'):
            self.assertEqual(decoded[key], base64.b64decode(files[key]))
        self.assertNotIn('ephemeral', settings)
        self.assertNotIn('agentName', settings)
        self.assertNotIn('disableUpdate', settings)
        self.assertNotIn('workFolder', settings)

    def test_native_runner_settings_boolean_is_also_explicitly_accepted(self):
        for value in (True, 'True', 'true', 'TRUE', 'TrUe'):
            with self.subTest(value=value):
                settings = self.settings()
                settings['Ephemeral'] = value
                self.assertIs(json.loads(decode(encode(envelope(settings)), NAME)['.runner'])['Ephemeral'], True)

    def test_false_missing_and_ambiguous_boolean_types_fail_closed(self):
        for value in (False, 'False', 'false', 'FALSE', ' True ', '', 'yes', '1', 0, 1, None, [], {}):
            with self.subTest(value=value):
                settings = self.settings()
                settings['Ephemeral'] = value
                with self.assertRaises(ValueError):
                    decode(encode(envelope(settings)), NAME)
        settings = self.settings()
        del settings['Ephemeral']
        with self.assertRaises(ValueError):
            decode(encode(envelope(settings)), NAME)

    def test_runner_name_must_match_exactly_and_never_gets_rewritten(self):
        for value in ('another-allocation', NAME.upper(), '', 42, None):
            with self.subTest(value=value):
                settings = self.settings()
                settings['AgentName'] = value
                with self.assertRaisesRegex(ValueError, 'identity differs'):
                    decode(encode(envelope(settings)), NAME)
        settings = self.settings()
        del settings['AgentName']
        with self.assertRaises(ValueError):
            decode(encode(envelope(settings)), NAME)
        for expected in ('', 42, None):
            with self.assertRaises(ValueError):
                decode(encode(envelope(self.settings())), expected)

    def test_protected_aliases_and_duplicate_fields_are_rejected(self):
        for canonical, alias in (('Ephemeral', 'ephemeral'), ('AgentName', 'agentName'),
                                 ('WorkFolder', 'workFolder'), ('DisableUpdate', 'disableUpdate')):
            for retain_canonical in (False, True):
                with self.subTest(field=canonical, retain=retain_canonical):
                    settings = self.settings()
                    settings[alias] = settings[canonical]
                    if not retain_canonical:
                        del settings[canonical]
                    with self.assertRaises(ValueError):
                        decode(encode(envelope(settings)), NAME)
        duplicate = b'{"AgentName":"sluicework-spot-example","Ephemeral":"False","Ephemeral":"True"}'
        with self.assertRaisesRegex(ValueError, 'Ambiguous'):
            decode(encode(envelope(duplicate)), NAME)
        files = envelope(self.settings())
        duplicate_outer = '{' + ','.join(json.dumps(k)+':'+json.dumps(v) for k, v in files.items()) + ',".runner":'+json.dumps(files['.runner'])+'}'
        with self.assertRaisesRegex(ValueError, 'Ambiguous'):
            decode(base64.b64encode(duplicate_outer.encode()).decode(), NAME)

    def test_file_whitelist_and_payload_types_are_enforced(self):
        good = envelope(self.settings())
        for files in (dict(good, **{'../escape': good['.runner']}),
                      {k: v for k, v in good.items() if k != '.credentials_rsaparams'},
                      dict(good, **{'.runner': {}}), [], None):
            with self.subTest(files=type(files).__name__), self.assertRaises(ValueError):
                decode(encode(files), NAME)
        for settings in ([], None, 'not-an-object'):
            with self.assertRaises(ValueError):
                decode(encode(envelope(settings)), NAME)

    def test_invalid_base64_json_and_utf8_are_rejected(self):
        for value in ('not base64!', base64.b64encode(b'not json').decode()):
            with self.assertRaises(ValueError):
                decode(value, NAME)
        for raw in (b'not json', b'\xff', b'{"Ephemeral":'):
            with self.assertRaises(ValueError):
                decode(encode(envelope(raw)), NAME)
        files = envelope(self.settings())
        files['.credentials'] = 'invalid base64!'
        with self.assertRaises(ValueError):
            decode(encode(files), NAME)


if __name__ == '__main__':
    unittest.main()
