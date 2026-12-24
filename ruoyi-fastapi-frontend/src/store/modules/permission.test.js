import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { defineComponent, h, isReactive, reactive } from 'vue'

// Provide Pinia defineStore global expected by unplugin-auto-import when loading permission.js under Node
globalThis.defineStore = (id, options) => ({ id, options })

const STUB_PREFIX = 'stub:permission-test/'
const stubModules = {
  '@/plugins/auth': 'export default { hasPermiOr: () => true, hasRoleOr: () => true }',
  '@/router': 'export const constantRoutes = []; export const dynamicRoutes = []; export default { addRoute: () => {} }',
  '@/api/menu': 'export const getRouters = async () => ({ data: [] })',
  '@/layout/index': 'export default { name: "Layout" }',
  '@/components/ParentView': 'export default { name: "ParentView" }',
  '@/layout/components/InnerLink': 'export default { name: "InnerLink" }',
  '@/utils/ruoyi': 'export const getNormalPath = (p) => p',
  '@/views/error/404.vue': 'export default { name: "Error404" }'
}

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (Object.prototype.hasOwnProperty.call(stubModules, specifier)) {
      return { url: `${STUB_PREFIX}${specifier}`, shortCircuit: true }
    }
    return nextResolve(specifier, context)
  },
  load(url, context, nextLoad) {
    if (url.startsWith(STUB_PREFIX)) {
      const key = url.slice(STUB_PREFIX.length)
      return { format: 'module', source: stubModules[key], shortCircuit: true }
    }
    if (url.endsWith('/src/store/modules/permission.js')) {
      const raw = readFileSync(fileURLToPath(url), 'utf8')
      const transformed = raw.replace(
        "import.meta.glob('./../../views/**/*.vue')",
        '({})'
      )
      return { format: 'module', source: transformed, shortCircuit: true }
    }
    return nextLoad(url, context)
  }
})

const { wrapViewComponent, createViewLoader, filterAsyncRouter } = await import('./permission.js')

function makeComp(name, label) {
  return defineComponent({ name, render: () => h('div', label) })
}

describe('permission.js view name alignment & tagsView keep-alive cache', () => {
  it('reuses original component directly when component name already matches routeName', () => {
    const cache = new Map()
    const ExactComp = makeComp('SentimentNewsIndex', 'ok')
    const result = wrapViewComponent({ default: ExactComp }, 'sentiment/news/index', 'SentimentNewsIndex', cache)
    assert.equal(result, ExactComp)
    assert.equal(cache.size, 0)
  })

  it('wraps mismatched component with markRaw(defineComponent({ name: routeName })) and caches by (view, routeName)', () => {
    const cache = new Map()
    const InnerComp = makeComp('SentimentNews', 'news')

    const wrapped1 = wrapViewComponent({ default: InnerComp }, 'sentiment/news/index', 'SentimentNewsIndex', cache)
    const wrapped2 = wrapViewComponent({ default: InnerComp }, 'sentiment/news/index', 'SentimentNewsIndex', cache)

    assert.notEqual(wrapped1, InnerComp)
    assert.equal(wrapped1.name, 'SentimentNewsIndex')
    assert.equal(wrapped1, wrapped2)
    assert.equal(cache.size, 1)

    // Wrapped component must be markRaw so storing it in reactive route records never proxies it
    const reactiveHolder = reactive({ comp: wrapped1 })
    assert.equal(isReactive(reactiveHolder.comp), false)

    // setup() returns a render function delegating to InnerComp
    const renderFn = wrapped1.setup({}, { attrs: { foo: 'bar' }, slots: {} })
    const vnode = renderFn()
    assert.equal(vnode.type, InnerComp)
    assert.equal(vnode.props.foo, 'bar')
  })

  it('gives 6 routes sharing guide/index.vue distinct cached wrappers matching each route.name', async () => {
    const cache = new Map()
    const SharedGuide = makeComp('SubsystemGuide', 'guide')
    const loader = createViewLoader(
      { './../../views/guide/index.vue': async () => ({ default: SharedGuide }) },
      async () => ({ default: { name: 'Error404' } }),
      cache
    )

    const guideRouteNames = [
      'MarketGuideIndex',
      'TradeGuideIndex',
      'QuantGuideIndex',
      'SentimentGuideIndex',
      'AiGuideIndex',
      'AnalysisGuideIndex'
    ]

    const resolved = await Promise.all(guideRouteNames.map(name => loader('guide/index', name)()))
    assert.equal(new Set(resolved).size, 6)
    resolved.forEach((comp, idx) => {
      assert.equal(comp.name, guideRouteNames[idx])
    })

    // Second invocation reuses cached component instances
    const resolvedAgain = await Promise.all(guideRouteNames.map(name => loader('guide/index', name)()))
    resolvedAgain.forEach((comp, idx) => {
      assert.equal(comp, resolved[idx])
    })
  })

  it('passes route.name in filterAsyncRouter and falls back to 404 when view is missing', async () => {
    const cache = new Map()
    const ChatComp = makeComp('AiChat', 'chat')
    const NotFoundComp = makeComp('Error404', '404')
    const customLoader = createViewLoader(
      { './../../views/ai/chat/index.vue': async () => ({ default: ChatComp }) },
      async () => ({ default: NotFoundComp }),
      cache
    )

    const routes = [
      {
        path: '/ai',
        component: 'Layout',
        children: [
          { path: 'chat', name: 'Chat', component: 'ai/chat/index' },
          { path: 'missing', name: 'MissingPage', component: 'ai/does-not-exist/index' }
        ]
      }
    ]

    const filtered = filterAsyncRouter(routes, false, true, customLoader)
    assert.equal(filtered[0].component.name, 'Layout')

    const chatResolved = await filtered[0].children[0].component()
    assert.equal(chatResolved.name, 'Chat')

    const missingResolved = await filtered[0].children[1].component()
    assert.equal((missingResolved.default || missingResolved).name, 'Error404')
  })
})
