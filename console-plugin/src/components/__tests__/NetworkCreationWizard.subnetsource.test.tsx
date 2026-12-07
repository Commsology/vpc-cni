import { subnetSourceToRequest } from '../NetworkCreationWizard';

test('existing mode sends existing_subnet_id and no cidr', () => {
  expect(subnetSourceToRequest('existing', '10.0.0.0/24', 'sub-x')).toEqual({ existing_subnet_id: 'sub-x' });
});

test('create mode sends cidr and no existing_subnet_id', () => {
  expect(subnetSourceToRequest('create', '10.0.0.0/24', '')).toEqual({ cidr: '10.0.0.0/24' });
});
