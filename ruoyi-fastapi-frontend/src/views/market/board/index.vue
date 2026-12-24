<template>
  <div class="app-container">
    <div class="page-hero">
      <div><h2>行情台</h2><p>只读缓存报价 · 点入 K 线、详情或 AI 研判</p></div>
      <div class="acts">
        <el-select v-model="market" clearable placeholder="市场" class="mkt-sel" style="width:110px" @change="() => loadAll(false)">
          <el-option label="全部" value="" />
          <el-option label="美股" value="US" />
          <el-option label="港股" value="HK" />
          <el-option label="A股" value="CN" />
        </el-select>
        <el-input v-model="keyword" clearable placeholder="代码/名称" class="kw-input" style="width:160px" />
        <el-checkbox v-model="excludeWarrants" class="warrant-chk" @change="onExcludeWarrantsChange">过滤低价权证</el-checkbox>
        <el-button type="primary" :loading="loading" icon="Refresh" @click="() => loadAll(false)">刷新</el-button>
        <el-button v-if="!isPhone" type="success" icon="Monitor" @click="router.push('/trade/terminal')">专业交易终端</el-button>
      </div>
    </div>
    <el-row :gutter="12" class="mb16">
      <el-col :xs="8" :sm="8" v-for="ix in indices" :key="ix.symbol">
        <div class="idx-card" @click="goKline(ix)">
          <div class="name">
            <span>{{ ix.name }} <span class="sym">{{ ix.symbol }}</span></span>
            <span v-if="ix.dateBadge" class="idx-date">{{ ix.dateBadge }}</span>
          </div>
          <div class="price" :class="ix.up?'up':'down'">{{ ix.price ?? '--' }}</div>
          <div class="chg" :class="ix.up?'up':'down'">{{ ix.changeText || '--' }}</div>
        </div>
      </el-col>
    </el-row>
    <template v-if="isPhone">
      <div class="m-sortbar">
        <el-select v-model="mSort" @change="onMobileSort">
          <el-option label="按涨跌幅" value="change" />
          <el-option label="按最新价" value="price" />
          <el-option label="按代码" value="symbol" />
        </el-select>
        <el-button @click="toggleMobileOrder">{{ sortOrder === 'ascending' ? '升序 ↑' : '降序 ↓' }}</el-button>
      </div>
      <div class="m-card-list bd-mlist" v-loading="loading">
        <div v-for="row in paged" :key="(row.market || '') + row.symbol" class="m-card bd-card" @click="goDetail(row)">
          <div class="bd-name">
            <b>{{ row.name || row.symbol }}</b>
            <span class="sub"><span class="mono">{{ row.symbol }}</span> · {{ row.market }}</span>
          </div>
          <b class="bd-price mono">{{ row.price ?? '--' }}</b>
          <span class="bd-chg mono" :class="row.up ? 'bg-up' : 'bg-down'">{{ row.changeText || '--' }}</span>
          <div class="bd-acts">
            <el-button size="small" @click.stop="goKline(row)">K线</el-button>
            <el-button size="small" @click.stop="goAi(row)">AI研判</el-button>
          </div>
        </div>
        <el-empty v-if="!loading && !paged.length" :image-size="64" description="暂无报价" />
      </div>
    </template>
    <el-table v-else v-loading="loading" :data="paged" stripe @sort-change="onSort">
      <el-table-column prop="market" label="市场" width="80"/>
      <el-table-column prop="symbol" label="代码" width="110" sortable="custom"/>
      <el-table-column prop="name" label="名称" min-width="120"/>
      <el-table-column prop="price" label="最新价" width="110" sortable="custom"/>
      <el-table-column prop="change" label="涨跌幅%" width="120" sortable="custom">
        <template #default="{row}"><span :class="row.up?'up':'down'">{{ row.changeText }}</span></template>
      </el-table-column>
      <el-table-column label="操作" width="200">
        <template #default="{row}">
          <el-button link type="primary" @click="goKline(row)">K线</el-button>
          <el-button link type="primary" @click="goDetail(row)">详情</el-button>
          <el-button link type="primary" @click="goAi(row)">AI研判</el-button>
        </template>
      </el-table-column>
    </el-table>
    <!-- 全市场上万条：分页渲染，避免一次画几十万个节点卡死浏览器 -->
    <el-pagination
      v-if="sorted.length > pageSize"
      class="board-pager"
      small
      background
      :pager-count="isPhone ? 5 : 7"
      :layout="isPhone ? 'prev, pager, next' : 'total, sizes, prev, pager, next'"
      :page-sizes="[20, 50, 100]"
      :total="sorted.length"
      v-model:current-page="page"
      v-model:page-size="pageSize"
      @current-change="syncQuoteSub"
      @size-change="syncQuoteSub"
    />
  </div>
</template>
<script setup name="MarketBoard">
import { shallowRef } from 'vue'
import { getBoardQuotes } from '@/api/market'
import { applyQuotePatch, getQuotesHub } from '@/composables/useMarketQuotesWs'
import { useIsPhone } from '@/composables/useIsPhone'
const router=useRouter()
const isPhone=useIsPhone()
const loading=ref(false)
const rows=shallowRef([])
const indices=shallowRef([])
const market=ref('')
const keyword=ref('')
const debouncedKeyword=ref('')
const excludeWarrants=ref(true)
const boardAsOf=ref('')
const sortProp=ref('change')
const sortOrder=ref('descending')
let quoteTimer=null
let kwTimer=null
let unsubQuotes=null
function isLowPriceWarrant(row){
  if(!row||isIndexRow(row)) return false
  const mkt=normalizeMarket(row.market)
  const sym=String(row.symbol||'').trim().toUpperCase()
  const name=String(row.name||'').trim()
  const price=Number(row.last??row.price)
  const isLowPrice=Number.isFinite(price)&&price>0&&price<1
  if(/warrant|权证|认购证|认沽证/i.test(name)) return true
  if(mkt==='US'){
    if(/[.\-_](WS|WT|W)$/.test(sym)) return true
    if(sym.length>=5&&/(WW|WS|WT)$/.test(sym)) return true
    if(sym.length>=5&&sym.endsWith('W')&&isLowPrice) return true
  }
  return false
}
const sorted=computed(()=>{
  const kw=String(debouncedKeyword.value||'').trim().toUpperCase()
  let arr=excludeWarrants.value ? rows.value.filter(r=>!isLowPriceWarrant(r)) : [...rows.value]
  if(kw) arr=arr.filter(r=>String(r.symbol||'').toUpperCase().includes(kw)||String(r.name||'').toUpperCase().includes(kw))
  const p=sortProp.value, o=sortOrder.value
  if(!p||!o) return arr
  arr.sort((a,b)=>{
    if(p==='symbol'){
      const cmp=String(a.symbol||'').localeCompare(String(b.symbol||''), undefined, { numeric: true, sensitivity: 'base' })
      return o==='ascending'?cmp:-cmp
    }
    const key=p==='price'?'last':p
    const av=a[key]==null||Number.isNaN(Number(a[key]))?-Infinity:Number(a[key])
    const bv=b[key]==null||Number.isNaN(Number(b[key]))?-Infinity:Number(b[key])
    return o==='ascending'?av-bv:bv-av
  })
  return arr
})
const page=ref(1)
const pageSize=ref(50)
const paged=computed(()=>{
  const start=(page.value-1)*pageSize.value
  return sorted.value.slice(start, start+pageSize.value)
})
watch(keyword, (v)=>{
  if(kwTimer){ clearTimeout(kwTimer); kwTimer=null }
  const val=String(v||'')
  if(!val){
    debouncedKeyword.value=''
    page.value=1
    nextTick(syncQuoteSub)
    return
  }
  kwTimer=setTimeout(()=>{
    kwTimer=null
    debouncedKeyword.value=val
    page.value=1
    nextTick(syncQuoteSub)
  }, 250)
})
function onSort({prop,order}){ sortProp.value=prop; sortOrder.value=order; page.value=1; nextTick(syncQuoteSub) }
// 手机：下拉排序
const mSort=ref('change')
function onMobileSort(v){ onSort({ prop:v, order: v==='symbol' ? 'ascending' : (sortOrder.value||'descending') }) }
function toggleMobileOrder(){ onSort({ prop: sortProp.value||mSort.value, order: sortOrder.value==='ascending' ? 'descending' : 'ascending' }) }
function goKline(r){ router.push({path:'/market/kline', query:{symbol:r.symbol, market:r.market||'US'}}) }
function goDetail(r){ router.push({path:'/market/symbol', query:{symbol:r.symbol, market:r.market||'US'}}) }
function goAi(r){ router.push({path:'/market/ai-workbench', query:{symbol:r.symbol, market:r.market||'US'}}) }
function normalizeMarket(m){
  const u=String(m||'US').trim().toUpperCase()
  if(u==='HK'||u==='HKEX') return 'HK'
  if(u==='CN'||u==='A'||u==='SH'||u==='SZ'||u==='CSI') return 'CN'
  return 'US'
}
function isIndexRow(row){
  const cat=String(row&&(row.category||row.kind||row.type)||'').toLowerCase()
  if(cat==='index') return true
  const sym=String(row&&row.symbol||'')
  return sym.startsWith('^')||sym.startsWith('.')
}
function formatBoardPrice(price){
  if(price==null||!Number.isFinite(price)) return null
  const abs=Math.abs(price)
  return abs>0&&abs<1 ? price.toFixed(4) : price.toFixed(2)
}
function buildDateBadge(item, fallbackAsOf){
  const raw=String(item.tradeDate||item.date||item.asOf||item.quoteTime||fallbackAsOf||'').trim()
  const m=raw.match(/(\d{4})[-/](\d{2})[-/](\d{2})/)
  const mmdd=m ? `${m[2]}-${m[3]}` : ''
  if(!mmdd) return ''
  const src=String(item.source||'').toLowerCase()
  if(src==='live'||src==='longbridge') return `${mmdd} 实时`
  return `${mmdd} EOD`
}
function formatQuote(item, fallbackAsOf=''){
  const rawPrice=item.last!=null?item.last:item.price
  const price=rawPrice==null?null:Number(rawPrice)
  const change=item.changePct!=null?item.changePct:(item.changeRate==null?item.change:item.changeRate)
  const nChange=Number(change)
  const hasChange=change!=null&&!Number.isNaN(nChange)
  return {
    ...item,
    market:normalizeMarket(item.market),
    price:formatBoardPrice(price),
    last:price==null||Number.isNaN(price)?item.last:price,
    change:hasChange?nChange:change,
    changeRate:hasChange?nChange:item.changeRate,
    changePct:hasChange?nChange:item.changePct,
    changeText:hasChange?`${nChange>=0?'+':''}${nChange.toFixed(2)}%`:(item.changeText||'--'),
    up:hasChange?nChange>=0:(item.up==null?true:!!item.up),
    dateBadge:isIndexRow(item)?buildDateBadge(item, fallbackAsOf):''
  }
}
function onExcludeWarrantsChange(){
  page.value=1
  loadAll(false)
}
function dropQuoteSub(){
  if(unsubQuotes){ unsubQuotes(); unsubQuotes=null }
}
function syncQuoteSub(){
  dropQuoteSub()
  // 只订阅当前页可见的报价，不再一次订阅全市场上万只
  const pairs=(paged.value||[]).filter(r=>r&&r.symbol&&!isIndexRow(r)).map(r=>({symbol:r.symbol, market:normalizeMarket(r.market)}))
  if(!pairs.length) return
  unsubQuotes=getQuotesHub().subscribeQuotes(pairs, (payload)=>{
    const items=(payload&&payload.items)||[]
    if(!items.length) return
    const patchMap=new Map()
    for(const q of items){
      if(!q?.symbol) continue
      const sym=String(q.symbol).toUpperCase()
      patchMap.set(`${sym}|${normalizeMarket(q.market)}`, q)
      if(!patchMap.has(sym)) patchMap.set(sym, q)
    }
    const prev=rows.value
    const next=prev.slice()
    let changed=false
    for(let i=0;i<prev.length;i++){
      const r=prev[i]
      const sym=String(r.symbol||'').toUpperCase()
      const q=patchMap.get(`${sym}|${normalizeMarket(r.market)}`)||patchMap.get(sym)
      if(!q) continue
      const patched=applyQuotePatch([r], [q])[0]
      if(patched && patched!==r){
        next[i]=formatQuote(patched)
        changed=true
      }
    }
    if(changed) rows.value=next
  })
}
async function loadAll(silent=false){
  if(!silent) loading.value=true
  try{
    const res=await getBoardQuotes({
      market: market.value || undefined,
      lite: 1,
      excludeWarrants: excludeWarrants.value ? 1 : 0
    })
    const payload=res.data||{}
    boardAsOf.value=payload.asOf||''
    indices.value=(payload.indices||[]).map(it=>formatQuote(it, boardAsOf.value))
    rows.value=(payload.rows||payload.quotes||[]).map(it=>formatQuote(it, boardAsOf.value))
    if(!silent) page.value=1
    syncQuoteSub()
  } finally { if(!silent) loading.value=false }
}
function stopQuoteTimer(){
  if(quoteTimer){ clearInterval(quoteTimer); quoteTimer=null }
}
function startQuoteTimer(){
  stopQuoteTimer()
  quoteTimer=setInterval(()=>loadAll(true), 60000)
}
let pageActive=false
function handleVisibility(){
  if(!pageActive) return
  if(document.visibilityState==='visible'){
    if(!quoteTimer) startQuoteTimer()
    syncQuoteSub()
  } else {
    stopQuoteTimer()
    dropQuoteSub()
  }
}
onMounted(()=>{
  pageActive=true
  loadAll()
  startQuoteTimer()
  document.addEventListener('visibilitychange', handleVisibility)
})
onActivated(()=>{
  pageActive=true
  startQuoteTimer()
  if(!rows.value.length) loadAll(true)
  else syncQuoteSub()
})
onDeactivated(()=>{ pageActive=false; if(kwTimer){ clearTimeout(kwTimer); kwTimer=null } stopQuoteTimer(); dropQuoteSub() })
onBeforeUnmount(()=>{
  pageActive=false
  if(kwTimer){ clearTimeout(kwTimer); kwTimer=null }
  document.removeEventListener('visibilitychange', handleVisibility)
  stopQuoteTimer()
  dropQuoteSub()
})
</script>
<style scoped lang="scss">
@use "@/assets/styles/mobile-mixins.scss" as m;
.page-hero{display:flex;justify-content:space-between;align-items:center;margin-bottom:16px;flex-wrap:wrap;gap:10px}
.acts{display:flex;gap:8px;flex-wrap:wrap;align-items:center}
.page-hero h2{margin:0 0 4px;color:var(--text-emphasis)} .page-hero p{margin:0;color:var(--text-muted);font-size:13px}
.mb16{margin-bottom:16px}
.board-pager{margin-top:10px;justify-content:flex-end}
.idx-card{background:var(--surface-card,#fff);border:1px solid var(--border-soft);border-radius:14px;padding:14px;margin-bottom:10px;cursor:pointer}
.idx-card .name{font-weight:600;color:var(--text-emphasis);display:flex;justify-content:space-between;align-items:baseline;gap:6px;flex-wrap:wrap} .sym{font-size:12px;color:var(--text-muted);margin-left:6px}
.idx-date{font-size:11px;font-weight:500;color:var(--text-muted,#909399);background:var(--el-fill-color-light);padding:1px 6px;border-radius:4px;white-space:nowrap}
.warrant-chk{margin-right:4px}
.price{font-size:24px;font-weight:700;margin:6px 0} .up{color:var(--stat-up,#dc2626)} .down{color:var(--stat-down,#059669)}

@include m.phone {
  .page-hero { margin-bottom: 10px; gap: 8px; h2 { font-size: var(--m-fs-xl); } }
  .acts { width: 100%; display: grid; grid-template-columns: 96px 1fr auto; gap: 8px;
    .mkt-sel, .kw-input { width: 100% !important; }
    :deep(.el-select__wrapper), :deep(.el-input__wrapper) { min-height: var(--m-tap); }
    .el-button { margin-left: 0; height: var(--m-tap); }
  }
  .mb16 { margin-bottom: 8px; }
  .el-row.mb16 { margin-left: -4px !important; margin-right: -4px !important; > .el-col { padding-left: 4px !important; padding-right: 4px !important; } }
  .idx-card { padding: 8px; margin-bottom: 8px; border-radius: 10px;
    .name { font-size: 12px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    .sym { display: none; }
    .price { font-size: 16px; margin: 2px 0; }
    .chg { font-size: 12px; }
  }
  .m-sortbar { display: flex; gap: 8px; margin-bottom: 8px; .el-select { flex: 1; } .el-button { margin-left: 0; } }
  .bd-mlist { min-height: 100px; }
  .bd-card { display: grid; grid-template-columns: 1fr auto auto; grid-template-areas: "name price chg" "name acts acts"; align-items: center; gap: 4px 10px; padding: 10px 12px; cursor: pointer;
    &:active { background: var(--el-fill-color-light); }
  }
  .bd-name { grid-area: name; min-width: 0; display: flex; flex-direction: column; gap: 2px;
    b { font-size: var(--m-fs-md); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    .sub { font-size: var(--m-fs-xs); color: var(--text-muted, #909399); }
  }
  .bd-price { grid-area: price; font-size: var(--m-fs-md); }
  .bd-chg { grid-area: chg; min-width: 74px; text-align: center; padding: 4px 6px; border-radius: 6px; color: #fff; font-weight: 600; font-size: 13px;
    &.bg-up { background: var(--stat-up, #dc2626); } &.bg-down { background: var(--stat-down, #059669); }
  }
  .bd-acts { grid-area: acts; display: flex; gap: 6px; justify-content: flex-end; .el-button { margin-left: 0; height: 28px; padding: 0 10px; } }
  .mono { font-family: 'SF Mono', Menlo, Consolas, monospace; }
  .board-pager { justify-content: center; }
}
</style>
