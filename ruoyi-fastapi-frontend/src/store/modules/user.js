import router from '@/router'
import { ElMessageBox } from 'element-plus'
import { login, cdTokenLogin, logout, getInfo } from '@/api/login'
import { hasSession, clearClientSession } from '@/utils/auth'
import { isHttp, isEmpty } from "@/utils/validate"
import { isMobileLocation } from '@/app/guard'
import usePermissionStore from '@/store/modules/permission'
import useTagsViewStore from '@/store/modules/tagsView'
import { resetQuotesHub } from '@/composables/useMarketQuotesWs'
import defAva from '@/assets/images/profile.jpg'

const useUserStore = defineStore(
  'user',
  {
    state: () => ({
      authenticated: hasSession(),
      id: '',
      name: '',
      nickName: '',
      avatar: '',
      roles: [],
      permissions: []
    }),
    actions: {
      // 登录
      login(userInfo) {
        const username = userInfo.username.trim()
        const password = userInfo.password
        const code = userInfo.code
        const uuid = userInfo.uuid
        return new Promise((resolve, reject) => {
          login(username, password, code, uuid).then(() => {
            this.authenticated = true
            resolve()
          }).catch(error => {
            reject(error)
          })
        })
      },
      // 云壳等可信入口免密直达换票
      loginByDirectToken(token) {
        return cdTokenLogin(token).then((res) => {
          this.authenticated = true
          return res
        })
      },
      // 获取用户信息
      getInfo(requestConfig) {
        return new Promise((resolve, reject) => {
          getInfo(requestConfig).then(res => {
            const user = res.user
            let avatar = user.avatar || ""
            if (!isHttp(avatar)) {
              avatar = (isEmpty(avatar)) ? defAva : import.meta.env.VITE_APP_BASE_API + avatar
            }
            if (res.roles && res.roles.length > 0) { // 验证返回的roles是否是一个非空数组
              this.roles = res.roles
              this.permissions = res.permissions
            } else {
              this.roles = ['ROLE_DEFAULT']
            }
            this.id = user.userId
            this.name = user.userName
            this.nickName = user.nickName
            this.avatar = avatar
            const onMobile = isMobileLocation()
            /* 初始密码提示（PC 管理台）；移动壳无改密页，不打断 /app */
            if(res.isDefaultModifyPwd && !onMobile) {
              ElMessageBox.confirm('您的密码还是初始密码，请修改密码！',  '安全提示', {  confirmButtonText: '确定',  cancelButtonText: '取消',  type: 'warning' }).then(() => {
                router.push({ name: 'Profile', params: { activeTab: 'resetPwd' } })
              }).catch(() => {})
            }
            /* 过期密码提示 */
            if(!res.isDefaultModifyPwd && res.isPasswordExpired && !onMobile) {
              ElMessageBox.confirm('您的密码已过期，请尽快修改密码！',  '安全提示', {  confirmButtonText: '确定',  cancelButtonText: '取消',  type: 'warning' }).then(() => {
                router.push({ name: 'Profile', params: { activeTab: 'resetPwd' } })
              }).catch(() => {})
            }
            resolve(res)
          }).catch(error => {
            reject(error)
          })
        })
      },
      // 退出系统
      async logOut() {
        try {
          await logout()
        } catch {
          /* 服务端会话清理失败时仍必须清除本地登录态 */
        } finally {
          this.authenticated = false
          this.id = ''
          this.name = ''
          this.nickName = ''
          this.avatar = ''
          this.roles = []
          this.permissions = []
          clearClientSession()
          usePermissionStore().setRoutes([])
          usePermissionStore().setSidebarRouters([])
          usePermissionStore().setDefaultRoutes([])
          usePermissionStore().setTopbarRouters([])
          useTagsViewStore().delAllViews()
          resetQuotesHub()
        }
      }
    }
  })

export default useUserStore
