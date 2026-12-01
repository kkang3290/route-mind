import js from '@eslint/js'
import ts from 'typescript-eslint'
import hooks from 'eslint-plugin-react-hooks'

export default ts.config(
 { ignores: ['src/api/schema.d.ts'] },
 js.configs.recommended,
 ...ts.configs.recommended,
 { files: ['src/**/*.{ts,tsx}'], plugins: { 'react-hooks': hooks },
   rules: { 'react-hooks/rules-of-hooks': 'error', 'react-hooks/exhaustive-deps': 'error' } },
)
