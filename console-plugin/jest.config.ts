import type { Config } from 'jest';

const config: Config = {
  globalSetup: '<rootDir>/jest.global-setup.ts',
  testEnvironment: 'jsdom',
  transform: {
    '^.+\\.tsx?$': ['ts-jest', { tsconfig: 'tsconfig.jest.json' }],
  },
  moduleFileExtensions: ['ts', 'tsx', 'js', 'jsx', 'json'],
  moduleNameMapper: {
    '\\.(css|less|scss)$': '<rootDir>/src/__mocks__/styleMock.ts',
  },
  setupFilesAfterEnv: ['<rootDir>/src/setupTests.ts'],
  testMatch: ['<rootDir>/src/**/__tests__/**/*.test.(ts|tsx)'],
  // With a cold cache the first test of a suite pays for compiling the page and
  // its imports, which passes the 5 s default (and a different test did so on
  // each cold run). Every test takes well under a second once compiled.
  testTimeout: 30000,
};

export default config;
