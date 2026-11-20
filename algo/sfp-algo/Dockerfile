FROM python:3.12-slim
RUN pip install --no-cache-dir pymysql==1.1.1 tzdata
COPY algo.py /app/algo.py
ENV TZ=Asia/Shanghai PYTHONUNBUFFERED=1
CMD ["python", "/app/algo.py", "all", "--loop", "30"]
