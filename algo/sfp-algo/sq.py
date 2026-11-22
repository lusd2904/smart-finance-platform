# SECURITY (E6c, 2026-11-22): 任意 SQL 执行脚本，仅供运维在受控环境手工使用，禁止打包进镜像或在生产容器内调用。
# 必须显式设置 SFP_ALLOW_SQ=1 才会执行；建议改用只读账号连接。
import os as _os, sys as _sys
if _os.environ.get("SFP_ALLOW_SQ") != "1":
    _sys.stderr.write("sq.py disabled: set SFP_ALLOW_SQ=1 to run (ops only)\n")
    _sys.exit(2)
import os,sys,pymysql
c=pymysql.connect(host=os.environ['DB_HOST'],port=int(os.environ['DB_PORT']),user=os.environ['DB_USER'],password=os.environ['DB_PASSWORD'],database=os.environ['DB_NAME'])
cur=c.cursor()
for q in sys.stdin.read().split(';;'):
    q=q.strip()
    if not q: continue
    print('>>',q[:120].replace('\n',' '))
    try:
        import time;t0=time.time();cur.execute(q);print("time %.2fs"%(time.time()-t0))
        if cur.description:
            print(' | '.join(d[0] for d in cur.description))
            for r in cur.fetchall(): print(' | '.join(str(x) for x in r))
        else: print('ok',cur.rowcount); c.commit()
    except Exception as e: print('ERR',e)
