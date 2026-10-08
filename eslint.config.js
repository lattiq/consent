import js from '@eslint/js';
import noUnsanitized from 'eslint-plugin-no-unsanitized';
import globals from 'globals';

// Markup reaches the page only through setHtml() in web/consent-notice.js and console/dom.js.
// Their callers build strings with esc() or escapeHtml(). The XSS tests in web/test and
// console/test keep that claim honest.
const escape = { methods: ['esc', 'escapeHtml'] };

export default [
  { ignores: ['node_modules/', 'sdk/', 'web/demo/', 'console/demo/'] },
  js.configs.recommended,
  noUnsanitized.configs.recommended,
  {
    files: ['web/**/*.{js,mjs}', 'console/**/*.{js,mjs}'],
    languageOptions: {
      ecmaVersion: 'latest',
      sourceType: 'module',
      globals: { ...globals.browser, ...globals.node },
    },
    rules: {
      'no-unused-vars': ['error', { argsIgnorePattern: '^_' }],
      'no-unsanitized/property': ['error', { escape }],
      'no-unsanitized/method': ['error', { escape }],
    },
  },
];
