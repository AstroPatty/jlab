FROM ghcr.io/astral-sh/uv:python3.13-trixie-slim

RUN useradd -m -u 1000 -s /bin/bash jupyter

USER jupyter
WORKDIR /home/jupyter

COPY pyproject.toml pyproject.toml
COPY uv.lock uv.lock
RUN uv sync

RUN mkdir -p /home/jupyter/.jupyter/lab/user-settings/@jupyterlab/apputils-extension && \
    echo '{ "theme": "Catppuccin Macchiato" }' > \
    /home/jupyter/.jupyter/lab/user-settings/@jupyterlab/apputils-extension/themes.jupyterlab-settings && \
    chown -R jupyter:jupyter /home/jupyter/.jupyter

WORKDIR /home/jupyter/work

EXPOSE 8888
ENTRYPOINT ["/home/jupyter/.venv/bin/jupyter", "lab", "--no-browser", "--ip=0.0.0.0"]
