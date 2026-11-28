const screen = document.querySelector("#screen");
const status = document.querySelector("#status");
const reconnect = document.querySelector("#reconnect");
const fullscreen = document.querySelector("#fullscreen");
let connection;

async function connect() {
  status.textContent = "Подключение…";
  reconnect.hidden = true;
  fullscreen.hidden = true;
  try {
    const { default: RFB } = await import("/novnc/core/rfb.js");
    const endpoint = new URL(screen.dataset.socket, window.location.href);
    endpoint.protocol = "wss:";
    connection = new RFB(screen, endpoint.href);
    connection.scaleViewport = true;
    connection.addEventListener("connect", () => {
      status.textContent = "Подключено";
      fullscreen.hidden = !screen.requestFullscreen;
      connection.focus();
    });
    connection.addEventListener("disconnect", ({ detail }) => {
      status.textContent = detail.clean ? "Сессия отключена" : "Не удалось подключиться";
      reconnect.hidden = false;
      fullscreen.hidden = true;
    });
  } catch {
    status.textContent = "Не удалось загрузить окно браузера";
    reconnect.hidden = false;
  }
}

reconnect.addEventListener("click", connect);
fullscreen.addEventListener("click", async () => {
  try {
    await screen.requestFullscreen();
    connection.focus();
  } catch {
    status.textContent = "Полноэкранный режим недоступен";
  }
});
connect();
