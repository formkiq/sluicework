import { readFileSync } from 'node:fs'
import assert from 'node:assert/strict'
import test from 'node:test'
const template = JSON.parse(
  readFileSync(new URL('../../infrastructure/priority-queue/spot.json', import.meta.url)),
)

// Evaluate the actual parameter rules, including defaults and conditional
// assertions. Fail on unsupported intrinsics instead of accepting an untested
// branch. Live stack validation remains part of the receiving-org smoke.
function acceptsParameters(overrides) {
  const parameters = { ...Object.fromEntries(Object.entries(template.Parameters).map(([name, value]) => [name, value.Default])), NetworkMode: 'dedicated', ...overrides }
  for (const [name, definition] of Object.entries(template.Parameters)) {
    const value = parameters[name]
    if (value === undefined) continue // Required unrelated stack values are outside these rule fixtures.
    if (definition.AllowedValues && !definition.AllowedValues.includes(value)) return false
    if (definition.AllowedPattern && !new RegExp(definition.AllowedPattern).test(value)) return false
  }
  function evaluate(value) {
    if (value === null || typeof value !== 'object') return value
    const entries = Object.entries(value)
    assert.equal(entries.length, 1)
    const [operation, args] = entries[0]
    if (operation === 'Ref') { assert.ok(Object.hasOwn(parameters, args)); return parameters[args] }
    if (operation === 'Fn::Equals') { assert.equal(args.length, 2); return evaluate(args[0]) === evaluate(args[1]) }
    if (operation === 'Fn::Not') { assert.equal(args.length, 1); return !evaluate(args[0]) }
    if (operation === 'Fn::Or' || operation === 'Fn::And') {
      assert.ok(args.length >= 2 && args.length <= 10)
      const conditions = args.map(evaluate)
      assert.ok(conditions.every(value => typeof value === 'boolean'))
      return operation === 'Fn::Or' ? conditions.some(Boolean) : conditions.every(Boolean)
    }
    assert.fail(`Unsupported parameter-rule intrinsic: ${operation}`)
  }
  return Object.values(template.Rules).every(rule =>
    (rule.RuleCondition && !evaluate(rule.RuleCondition)) || rule.Assertions.every(assertion => evaluate(assertion.Assert)),
  )
}

test('private lifecycle delivery accepts native or Actions images and rejects missing prerequisites', () => {
  for (const enabled of [false, true]) for (const destination of [false, true]) {
    for (const native of [false, true]) for (const containers of [false, true]) for (const shell of [false, true]) {
      const accepted = acceptsParameters({
        HookDiagnosticsDelivery: String(enabled),
        HookDiagnosticsLogGroupArn: destination ? 'arn:aws:logs:us-east-1:123456789012:log-group:/example/private' : '',
        X64ImageId: native ? 'ami-00000000000000002' : '',
        ContainerImageId: containers ? 'ami-00000000000000003' : '',
        DockerImageId: shell ? 'ami-00000000000000004' : '',
      })
      assert.equal(accepted, !enabled || (destination && (native || containers)), JSON.stringify({ enabled, destination, native, containers, shell }))
    }
  }
  for (const destination of ['not-an-arn', 'arn:aws:logs:us-east-1:123456789012:log-group:/example/private:*']) {
    assert.equal(acceptsParameters({ HookDiagnosticsDelivery: 'true', HookDiagnosticsLogGroupArn: destination, X64ImageId: 'ami-00000000000000002' }), false)
  }
})
test('Spot infrastructure is optional, outbound-only and never provisions a standing runner', () => {
  const resources = Object.values(template.Resources)
  assert.ok(
    !resources.some((r) =>
      [
        'AWS::EC2::Instance',
        'AWS::AutoScaling::AutoScalingGroup',
        'AWS::EC2::NatGateway',
        'AWS::IAM::InstanceProfile',
      ].includes(r.Type),
    ),
  )
  const sg = template.Resources.RunnerSecurityGroup.Properties
  assert.deepEqual(sg.SecurityGroupIngress, [])
  assert.deepEqual(
    sg.SecurityGroupEgress.map((r) => [r.FromPort, r.ToPort]),
    [
      [80, 80],
      [443, 443],
    ],
  )
  const expand = statement => statement['Fn::If']
    ? statement['Fn::If'].slice(1).filter(branch => branch.Ref !== 'AWS::NoValue').flatMap(expand)
    : [statement]
  // Check both sides of conditional IAM statements, including opt-in reads.
  const statements = template.Resources.RunnerPermissions.Properties.PolicyDocument.Statement.flatMap(expand)
  assert.ok(
    !statements.some((s) => s.Action.includes('iam:PassRole') || s.Action.includes('ec2:*')),
  )
  const instance = statements.find((s) => s.Sid === 'BoundedSpotInstanceTypes')
  assert.equal(template.Parameters.X64ImageId.Default, '')
  assert.equal(template.Parameters.DockerImageId.Default, '')
  assert.equal(template.Parameters.ContainerImageId.Default, '')
  assert.deepEqual(template.Conditions.HasX64Capacity, { 'Fn::Or': [{ Condition: 'HasX64Image' }, { Condition: 'HasDockerImage' }, { Condition: 'HasContainerImage' }] })
  assert.deepEqual(instance.Condition.StringEquals['ec2:InstanceType']['Fn::If'], [
    'HasX64Capacity', ['c6gd.medium', 'c8gn.large', 'm8g.large', 'c6i.large', 'm6i.large'], ['c6gd.medium', 'c8gn.large', 'm8g.large'],
  ])
  const images = statements.find((s) => s.Sid === 'ApprovedImageAndNetwork').Resource
  assert.ok(images.some((r) => r['Fn::If']?.[0] === 'HasX64Image' && r['Fn::If'][1]['Fn::Sub'].endsWith('image/${X64ImageId}') && r['Fn::If'][2].Ref === 'AWS::NoValue'))
  for (const param of ['DockerImageId', 'ContainerImageId']) assert.ok(images.some(r => r['Fn::If']?.[1]?.['Fn::Sub']?.endsWith('image/${' + param + '}') && r['Fn::If'][2].Ref === 'AWS::NoValue'))
  assert.equal(instance.Condition.StringEquals['ec2:InstanceMarketType'], 'spot')
  assert.equal(instance.Condition.StringEquals['ec2:MetadataHttpTokens'], 'required')
  assert.equal(instance.Condition.Null['ec2:InstanceProfile'], 'true')
  const terminate = statements.find((s) => s.Sid === 'TerminateThisFleetOnly')
  assert.ok(terminate.Condition.StringEquals['ec2:ResourceTag/sluicework:backend'])
})
