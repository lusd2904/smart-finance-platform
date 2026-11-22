FROM python:3.12-slim
# E4f: 固定依赖版本并以非 root 用户运行
RUN pip install --no-cache-dir pymysql==1.1.1 tzdata==2024.2 \
    && useradd --system --uid 10001 --no-create-home --shell /usr/sbin/nologin sfpalgo
COPY algo.py /app/algo.py
ENV TZ=Asia/Shanghai PYTHONUNBUFFERED=1
USER 10001
CMD ["python", "/app/algo.py", "all", "--loop", "30"]
