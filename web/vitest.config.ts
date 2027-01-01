import path from 'path'
import { configDefaults, defineConfig, mergeConfig } from 'vitest/config'
import { isolatedTestFiles } from '../scripts/vitest-isolated-tests'
import viteConfig from './vite.config'

// Unit tests live under src; e2e/ holds Playwright specs.
const isolated = isolatedTestFiles(__dirname).filter((file) => file.startsWith('src/'))

export default mergeConfig(
  viteConfig,
  defineConfig({
    test: {
      // VM workers keep memory from finished files, so each is replaced past this.
      // Vitest reads the limit only here, not inside a project.
      vmMemoryLimit: '512MB',
      projects: [
        {
          extends: true,
          test: {
            name: 'shared',
            isolate: false,
            setupFiles: [path.resolve(__dirname, '../scripts/vitest-shared-setup.ts')],
            include: ['src/**/*.{test,spec}.?(c|m)[jt]s?(x)'],
            exclude: [...configDefaults.exclude, ...isolated],
          },
        },
        // A VM context per file in a warm worker, not a new process: about half the
        // time. What Node or Vitest creates (their errors, structuredClone results)
        // comes from outside the context and fails instanceof, in tests and in the
        // code they cover. Match it by content, and mock a failed fetch with an
        // error made in the test.
        {
          extends: true,
          test: {
            name: 'isolated',
            include: isolated,
            pool: 'vmForks',
            setupFiles: [
              path.resolve(__dirname, '../scripts/vitest-shared-setup.ts'),
              path.resolve(__dirname, '../scripts/vitest-vm-setup.ts'),
            ],
          },
        },
      ],
    },
  }),
)
