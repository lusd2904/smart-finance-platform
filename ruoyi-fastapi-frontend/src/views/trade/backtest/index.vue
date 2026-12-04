<template>
  <div class="app-container">
    <div class="page-hero"><div><h2>策略回测</h2><p>用当前账户的 8 族因子档位对 MySQL 日K 做多回测，只看本登录账户的历史</p></div></div>
    <el-form :inline="true" class="mb16">
      <el-form-item label="标的"><el-input v-model="form.symbol" style="width:120px"/></el-form-item>
      <el-form-item label="市场">
        <el-select v-model="form.market" style="width:100px"><el-option label="US" value="US"/><el-option label="HK" value="HK"/><el-option label="CN" value="CN"/></el-select>
      </el-form-item>
      <el-form-item label="档位">
        <el-select v-model="form.strategyProfile" style="width:120px">
          <el-option label="均衡" value="balanced"/>
          <el-option label="保守" value="conservative"/>
          <el-option label="进取" value="aggressive"/>
        </el-select>
      </el-form-item>
      <el-form-item label="天数"><el-input-number v-model="form.days" :min="60" :max="500"/></el-form-item>
      <el-form-item><el-button type="primary" :loading="running" @click="run">运行回测</el-button></el-form-item>
    </el-form>
    <el-row :gutter="16">
      <el-col :md="10" :xs="24">
        <el-card shadow="never"><template #header>历史回测</template>
          <el-table :data="list" size="small" @row-click="show">
            <el-table-column prop="symbol" label="标的" width="90"/>
            <el-table-column prop="strategy" label="策略" min-width="140" show-overflow-tooltip/>
            <el-table-column prop="returnPct" label="收益%" width="90"/>
            <el-table-column prop="maxDrawdown" label="回撤%" width="80"/>
            <el-table-column prop="trades" label="交易" width="70"/>
            <el-table-column prop="createTime" label="时间" min-width="140"/>
          </el-table>
        </el-card>
      </el-col>
      <el-col :md="14" :xs="24">
        <el-card shadow="never" v-loading="running"><template #header>权益曲线 · {{ current.symbol || '-' }} · {{ current.returnPct ?? '--' }}%</template>
          <el-alert v-if="current.sampleWarning" :title="current.sampleWarning" type="warning" show-icon :closable="false" style="margin-bottom:10px" />
          <div ref="chartRef" style="height:320px"></div>
          <div class="meta" v-if="current.message">
            {{ current.message }} · 终值 {{ current.finalEquity ?? '--' }} · 年化 {{ current.annualReturnPct != null ? current.annualReturnPct + '%' : '--' }} · 交易 {{ current.trades ?? '--' }}（回合 {{ current.roundTrips ?? '--' }}） · 胜率 {{ current.winRate ?? '--' }}% · Sharpe {{ current.sharpe ?? '--' }} · Sortino {{ current.sortino ?? '--' }} · Calmar {{ current.calmar ?? '--' }} · 换手率 {{ current.turnover != null ? current.turnover + '%' : '--' }}
          </div>
        </el-card>
      </el-col>
    </el-row>
  </div>
</template>
<script setup name="TradeBacktest">
import echarts from '@/utils/echarts'
import { runBacktest, listBacktests, getBacktest, listStrategyProfiles } from '@/api/trade'
import { applyChartTheme } from '@/utils/echartsTheme'
const {proxy}=getCurrentInstance()
const form=ref({symbol:'AAPL', market:'US', days:120, strategyProfile:'balanced'})
const running=ref(false); const list=ref([]); const current=ref({}); const chartRef=ref(); let chart
async function refreshList(){ const res=await listBacktests(); list.value=res.data||[] }
async function run(){
  running.value=true
  try{
    const res=await runBacktest(form.value); current.value=res.data||{}
    if(current.value.ok===false) proxy.$modal.msgError(current.value.message||'失败')
    else proxy.$modal.msgSuccess(current.value.message||'完成')
    render(); await refreshList()
  } catch { /* 错误提示已由请求拦截器弹出 */ } finally { running.value=false }
}
async function show(row){
  try {
    const res=await getBacktest(row.id); current.value=res.data||row; render()
  } catch { /* 错误提示已由请求拦截器弹出 */ }
}
function render(){
  if(!chartRef.value) return
  if(!chart || chart.isDisposed?.() || chart.getDom?.() !== chartRef.value){
    if(chart && !chart.isDisposed?.()) chart.dispose()
    chart=echarts.init(chartRef.value)
  }
  const eq=current.value.equity||[]
  const opt=applyChartTheme({
    tooltip:{trigger:'axis'},
    xAxis:{type:'category', data:eq.map(i=>i.date)},
    yAxis:{type:'value', scale:true},
    series:[{type:'line', smooth:true, data:eq.map(i=>i.equity), areaStyle:{opacity:0.08}, itemStyle:{color:'#6366f1'}}]
  })
  chart.setOption(opt, true)
}
onMounted(async()=>{
  try {
    const pf = await listStrategyProfiles()
    const active = (pf.data || []).find(p => p.active)
    if (active && active.profileCode) form.value.strategyProfile = active.profileCode
  } catch { /* 保持默认均衡 */ }
  window.addEventListener('resize', onResize)
  try { await refreshList() } catch { /* 错误提示已由请求拦截器弹出 */ }
})
function onResize(){ chart&&chart.resize() }
onBeforeUnmount(()=>{ window.removeEventListener('resize', onResize); if(chart){ chart.dispose(); chart=null } })
</script>
<style scoped>
.page-hero{margin-bottom:12px} .page-hero h2{margin:0 0 4px;color:var(--text-emphasis)} .page-hero p{margin:0;color:var(--text-muted);font-size:13px}
.mb16{margin-bottom:16px} .meta{margin-top:10px;font-size:13px;color:var(--text-muted)}
</style>
