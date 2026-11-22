import test from 'node:test'
import assert from 'node:assert/strict'
import { checkPasswordPolicy, createPasswordValidator } from './passwordPolicy.js'

test('passwordPolicy (S9a parity) accepts strong password meeting 3-of-4 classes and 8-72 bytes', () => {
  assert.equal(checkPasswordPolicy('Abcdef12', 'alice'), '')
  assert.equal(checkPasswordPolicy('Trade!2026', 'bob'), '')
})

test('passwordPolicy rejects short, overly long (>72 bytes), illegal chars, weak class count, or username substring', () => {
  assert.notEqual(checkPasswordPolicy('Ab1!', 'alice'), '')
  assert.notEqual(checkPasswordPolicy('abcdefgh', 'alice'), '')
  assert.notEqual(checkPasswordPolicy('12345678', 'alice'), '')
  assert.notEqual(checkPasswordPolicy('abcd1234', 'alice'), '')
  assert.notEqual(checkPasswordPolicy('xAlice123!', 'alice'), '')
  assert.notEqual(checkPasswordPolicy('Abcdef12<', 'alice'), '')
  assert.notEqual(checkPasswordPolicy('A1b!' + 'x'.repeat(70), 'alice'), '')
  assert.notEqual(checkPasswordPolicy('A1b!' + '密'.repeat(24), 'alice'), '')
})

test('createPasswordValidator adapts to Element Plus form validator callback', () => {
  const validator = createPasswordValidator(() => 'alice')
  let errResult = null
  validator(null, 'weak', (e) => {
    errResult = e
  })
  assert.ok(errResult instanceof Error)

  let okResult = 'unset'
  validator(null, 'StrongPass9!', (e) => {
    okResult = e
  })
  assert.equal(okResult, undefined)
})
