// A one-second tick for app.js. Timers in a worker keep their pace while the
// page is in the background.
setInterval(() => postMessage(0), 1000);
