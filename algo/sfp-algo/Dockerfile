FROM python:3.12-slim
# E4f: 固定依赖版本并以非 root 用户运行；P6: 安装 libgomp1 供 LightGBM OpenMP 使用，并限制单线程控内存
RUN apt-get update && apt-get install -y --no-install-recommends libgomp1 \
    && rm -rf /var/lib/apt/lists/* \
    && pip install --no-cache-dir \
        pymysql==1.1.1 \
        tzdata==2026.6 \
        numpy==2.1.3 \
        scipy==1.14.1 \
        scikit-learn==1.5.2 \
        lightgbm==4.5.0 \
    && useradd --system --uid 10001 --no-create-home --shell /usr/sbin/nologin sfpalgo
COPY algo.py ml_stats.py ml_ranker.py /app/
ENV TZ=Asia/Shanghai \
    PYTHONUNBUFFERED=1 \
    OMP_NUM_THREADS=1 \
    OPENBLAS_NUM_THREADS=1 \
    MKL_NUM_THREADS=1 \
    NUMEXPR_NUM_THREADS=1
USER 10001
CMD ["python", "/app/algo.py", "all", "--loop", "30"]
