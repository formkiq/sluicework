import json
import pathlib
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[2]

class StatusConsoleTemplate(unittest.TestCase):
    def setUp(self):
        self.template = json.loads((ROOT / 'infrastructure/priority-queue/service.json').read_text())

    def evaluate(self, value, params):
        if not isinstance(value, dict):
            return value
        if 'Ref' in value:
            return params[value['Ref']]
        if 'Fn::Equals' in value:
            a, b = value['Fn::Equals']
            return self.evaluate(a, params) == self.evaluate(b, params)
        if 'Fn::Not' in value:
            return not self.evaluate(value['Fn::Not'][0], params)
        if 'Fn::And' in value:
            return all(self.evaluate(v, params) for v in value['Fn::And'])
        raise AssertionError(value)

    def test_opt_in_requires_identity_and_default_is_disabled(self):
        self.assertEqual(self.template['Parameters']['StatusConsoleEnabled']['Default'], 'false')
        assertion = self.template['Rules']['StatusRequiresIdentity']['Assertions'][0]['Assert']
        params = dict(StatusOAuthClientId='synthetic-client', StatusOAuthSecretArn='synthetic-secret-arn', StatusGitHubUserIds='123')
        self.assertTrue(self.evaluate(assertion, params))
        for field in params:
            with self.subTest(field=field):
                self.assertFalse(self.evaluate(assertion, dict(params, **{field: ''})))

    def test_reader_cannot_write_queue_or_read_fleet(self):
        resources = self.template['Resources']
        statements = resources['StatusRole']['Properties']['Policies'][0]['PolicyDocument']['Statement']
        actions = {action for statement in statements for action in statement['Action']}
        self.assertEqual(actions, {'dynamodb:Query', 'dynamodb:BatchGetItem', 'secretsmanager:GetSecretValue', 'logs:CreateLogStream', 'logs:PutLogEvents'})
        request_read = next(s for s in statements if 'dynamodb:BatchGetItem' in s['Action'])
        self.assertEqual(request_read['Condition']['ForAllValues:StringLike']['dynamodb:LeadingKeys'], ['request:*'])
        query = next(s for s in statements if 'dynamodb:Query' in s['Action'])
        self.assertIn('active-requests', json.dumps(query['Resource']))
        function = resources['StatusFunction']['Properties']
        self.assertEqual(function['Environment']['Variables']['SLUICEWORK_STATUS_HTTP_ONLY'], '1')
        self.assertEqual(function['Code'], resources['Dispatcher']['Properties']['Code'])
        self.assertNotEqual(function['Role'], resources['Dispatcher']['Properties']['Role'])
        self.assertNotIn('StatusFunction', json.dumps(resources['Clock']))
        self.assertNotIn('AccessLogSettings', resources['StatusStage']['Properties'])
        self.assertEqual(resources['StatusInvokePermission']['Properties']['SourceAccount'], {'Ref': 'AWS::AccountId'})
        for name, resource in resources.items():
            if name.startswith('Status'):
                self.assertEqual(resource['Condition'], 'StatusEnabled')

    def test_browser_asset_burst_has_independent_execution_capacity(self):
        resources = self.template['Resources']
        browser_burst = resources['StatusStage']['Properties']['DefaultRouteSettings']['ThrottlingBurstLimit']
        self.assertGreaterEqual(resources['StatusFunction']['Properties']['ReservedConcurrentExecutions'], browser_burst)
        self.assertEqual(resources['Dispatcher']['Properties']['ReservedConcurrentExecutions'], 1)

    def test_apis_without_openapi_require_a_name_and_protocol(self):
        for name, resource in self.template['Resources'].items():
            if resource['Type'] != 'AWS::ApiGatewayV2::Api':
                continue
            properties = resource['Properties']
            if 'Body' in properties or 'BodyS3Location' in properties:
                continue
            with self.subTest(resource=name):
                api_name = properties.get('Name')
                self.assertIsInstance(api_name, str)
                self.assertTrue(api_name.strip())
                self.assertIn(properties.get('ProtocolType'), ('HTTP', 'WEBSOCKET'))
