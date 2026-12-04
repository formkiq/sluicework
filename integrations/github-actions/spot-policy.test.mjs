import { readFileSync } from 'node:fs'
import assert from 'node:assert/strict'
import test from 'node:test'
const template = JSON.parse(
  readFileSync(new URL('../../infrastructure/priority-queue/spot.json', import.meta.url)),
)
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
