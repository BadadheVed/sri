// react-markdown and remark-gfm, and about eighty packages they pull in
// (unified, remark-*, mdast-*, micromark*, hast-*, unist-*, vfile...), ship as
// ES modules only, which Jest cannot load as they are. They are matched here by
// name and compiled to CommonJS like the app's own code. To see which packages
// need it after an upgrade, look for "type": "module" in their package.json.
const ESM_PACKAGES = [
  'react-markdown', 'remark-.*', 'unified', 'bail', 'trough', 'devlop', 'vfile.*', 'zwitch', 'ccount',
  'mdast-.*', 'micromark.*', 'unist-.*', 'hast-.*', 'estree-util-.*', 'html-url-attributes',
  'decode-named-character-reference', 'character-entities.*', 'character-reference-invalid',
  'is-alphabetical', 'is-alphanumerical', 'is-decimal', 'is-hexadecimal', 'is-plain-obj',
  'parse-entities', 'property-information', 'space-separated-tokens', 'comma-separated-tokens',
  'stringify-entities', 'trim-lines', 'longest-streak', 'markdown-table', '@ungap/structured-clone',
  'escape-string-regexp', // the v5 nested under mdast-util-find-and-replace
]

const tsJest = ['ts-jest', {
  tsconfig: {
    jsx: 'react-jsx',
    allowJs: true,
  },
}]

module.exports = {
  preset: 'ts-jest',
  testEnvironment: 'jsdom',
  testMatch: ['**/tests/**/*.test.ts', '**/tests/**/*.test.tsx'],
  moduleNameMapper: {
    // Stylesheets (the global-error page imports globals.css) have no meaning in jsdom.
    '\\.css$': '<rootDir>/tests/style-stub.js',
    '^@/(.*)$': '<rootDir>/$1',
  },
  transform: {
    '^.+\\.tsx?$': tsJest,
    '^.+\\.m?jsx?$': tsJest,
  },
  transformIgnorePatterns: [`/node_modules/(?!(?:${ESM_PACKAGES.join('|')})/)`],
}
