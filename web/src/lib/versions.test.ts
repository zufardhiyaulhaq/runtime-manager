import { describe, expect, it } from 'vitest'
import { isOlder, newestVersion, sortVersions } from './versions'

const sorted = (...list: string[]) => sortVersions(list, (v) => v)

describe('sortVersions', () => {
  it('puts the newest version first, by number and not by text', () => {
    expect(sorted('1.9.0', '1.10.0', '1.2.0', '10.0.0')).toEqual([
      '10.0.0',
      '1.10.0',
      '1.9.0',
      '1.2.0',
    ])
  })

  it('reads versions with and without a leading v, also in one list', () => {
    expect(sorted('v1.9.0', '1.10.0', 'v1.11.0')).toEqual(['v1.11.0', '1.10.0', 'v1.9.0'])
  })

  it('puts a pre-release below its release, in the order of semver', () => {
    const want = [
      '1.0.0',
      '1.0.0-rc.11',
      '1.0.0-rc.2',
      '1.0.0-beta',
      '1.0.0-alpha.beta',
      '1.0.0-alpha.1',
      '1.0.0-alpha',
      '0.9.0',
    ]
    expect(sorted(...[...want].reverse())).toEqual(want)
  })

  it('reads a short version as Helm does, and ignores build data', () => {
    expect(sorted('1.2', '1.10', '1.9.1')).toEqual(['1.10', '1.9.1', '1.2'])
    expect(sorted('1.0.0+b', '1.0.0+a', '1.0.1')).toEqual(['1.0.1', '1.0.0+a', '1.0.0+b'])
  })

  it('puts what is not semver last, in text order', () => {
    expect(sorted('nightly', '1.0.0', 'edge', '1.1.0')).toEqual([
      '1.1.0',
      '1.0.0',
      'edge',
      'nightly',
    ])
  })

  it('does not change the list it gets', () => {
    const list = ['1.0.0', '2.0.0']
    sortVersions(list, (v) => v)
    expect(list).toEqual(['1.0.0', '2.0.0'])
  })
})

describe('isOlder', () => {
  it.each([
    ['1.9.0', '1.10.0', true],
    ['v1.13.0', '1.14.0', true],
    ['1.0.0-rc.1', '1.0.0', true],
    ['1.10.0', '1.9.0', false],
    ['1.0.0', 'v1.0.0', false],
    ['edge', 'nightly', false],
    ['edge', '1.0.0', false],
  ])('%s is older than %s: %s', (a, b, want) => {
    expect(isOlder(a, b)).toBe(want)
  })
})

describe('newestVersion', () => {
  it('takes a release before a newer pre-release', () => {
    expect(newestVersion(['2.0.0-rc.1', '1.9.0', '1.10.0'], (v) => v)).toBe('1.10.0')
  })

  it('takes a pre-release when there is no release', () => {
    expect(newestVersion(['2.0.0-rc.1', '2.0.0-rc.2', 'edge'], (v) => v)).toBe('2.0.0-rc.2')
    expect(newestVersion([], (v: string) => v)).toBeUndefined()
  })
})
