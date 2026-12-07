// A fixed zone so tests that show local times give the same text everywhere.
export default async function globalSetup(): Promise<void> {
  process.env.TZ = 'Europe/Paris';
}
