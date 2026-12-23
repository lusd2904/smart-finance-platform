FROM python:3.12-slim
# E4f: 固定依赖版本并以非 root 用户运行；P6: 安装 libgomp1 供 LightGBM OpenMP 使用，并限制单线程控内存
# ARCH-10: 通过单一 requirements.txt（含 tzdata 等锁定依赖）管理 Python 运行时依赖
WORKDIR /app
COPY requirements.txt /app/requirements.txt
RUN apt-get update && apt-get install -y --no-install-recommends libgomp1 \
    && rm -rf /var/lib/apt/lists/* \
    && pip install --no-cache-dir -r /app/requirements.txt \
    && useradd --system --uid 10001 --no-create-home --shell /usr/sbin/nologin sfpalgo
COPY algo.py ml_stats.py ml_ranker.py /app/
ENV TZ=Asia/Shanghai \
    PYTHONUNBUFFERED=1 \
    OMP_NUM_THREADS=1 \
    OPENBLAS_NUM_THREADS=1 \
    MKL_NUM_THREADS=1 \
    NUMEXPR_NUM_THREADS=1
USER 10001
# ARCH-05: 校验 /tmp/algo_heartbeat 在 90 分钟（5400 秒）内有原子刷新
HEALTHCHECK --interval=60s --timeout=10s --start-period=300s --retries=3 \
    CMD python -c "import os,sys,time; p='/tmp/algo_heartbeat'; sys.exit(0 if os.path.exists(p) and (time.time()-os.path.getmtime(p))<=5400 else 1)"
CMD ["python", "/app/algo.py", "all", "--loop", "30"]
