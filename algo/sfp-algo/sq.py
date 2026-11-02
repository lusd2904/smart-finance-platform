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
