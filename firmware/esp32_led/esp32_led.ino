#include <ArduinoJson.h>
#include <WebSocketsClient.h>
#include <WiFi.h>
#include <string.h>
#include <time.h>

#include "secrets.h"

static constexpr char WS_PATH[] = "/devices/" HOMELAB_DEVICE_ID "/ws";
static constexpr char WS_HEADERS[] = "Authorization: Bearer " HOMELAB_DEVICE_TOKEN;
static constexpr size_t MAX_MESSAGE_BYTES = 12 * 1024;
static constexpr unsigned long REGISTER_TIMEOUT_MS = 5000;
static constexpr unsigned long WIFI_RETRY_MS = 10000;
static constexpr time_t MIN_VALID_TIME = 1704067200;

static WebSocketsClient socketClient;
static bool ledOn = false;
static bool socketStarted = false;
static bool socketConnected = false;
static bool clockStarted = false;
static bool registered = false;
static bool awaitingRegistration = false;
static unsigned long registrationStarted = 0;
static unsigned long lastWifiAttempt = 0;

static const char* getLed(JsonObjectConst arguments, JsonObject result) {
  if (arguments.size() != 0) {
    return "get_led expects an empty arguments object";
  }
  result["on"] = ledOn;
  return nullptr;
}

static const char* setLed(JsonObjectConst arguments, JsonObject result) {
  if (arguments.size() != 1 || !arguments["on"].is<bool>()) {
    return "set_led expects the boolean argument on";
  }
  ledOn = arguments["on"].as<bool>();
  digitalWrite(LED_PIN, ledOn == LED_ACTIVE_HIGH ? HIGH : LOW);
  result["on"] = ledOn;
  return nullptr;
}

struct Tool {
  const char* name;
  const char* description;
  const char* schema;
  const char* (*run)(JsonObjectConst, JsonObject);
};

static const Tool tools[] = {
    {"get_led", "Baca keadaan LED.", R"({"type":"object","additionalProperties":false})", getLed},
    {"set_led", "Nyalakan atau matikan LED.",
     R"({"type":"object","properties":{"on":{"type":"boolean"}},"required":["on"],"additionalProperties":false})",
     setLed},
};

static bool sendMessage(const JsonDocument& document) {
  const size_t size = measureJson(document);
  if (document.overflowed() || size > MAX_MESSAGE_BYTES) {
    Serial.println("Pesan WebSocket melebihi kapasitas.");
    return false;
  }
  String body;
  if (!body.reserve(size) || serializeJson(document, body) != size) {
    return false;
  }
  return socketClient.sendTXT(body);
}

static bool sendManifest() {
  JsonDocument document;
  document["type"] = "register";
  document["version"] = 1;
  document["device_id"] = HOMELAB_DEVICE_ID;
  document["name"] = DEVICE_NAME;
  document["description"] = DEVICE_DESCRIPTION;
  JsonArray entries = document["tools"].to<JsonArray>();
  for (const Tool& tool : tools) {
    JsonObject entry = entries.add<JsonObject>();
    entry["name"] = tool.name;
    entry["description"] = tool.description;
    entry["input_schema"] = serialized(tool.schema);
  }
  awaitingRegistration = sendMessage(document);
  registrationStarted = millis();
  return awaitingRegistration;
}

static void handleInvocation(const JsonDocument& message) {
  const char* requestId = message["request_id"].as<const char*>();
  const char* toolName = message["tool"].as<const char*>();
  if (requestId == nullptr) {
    return;
  }

  JsonDocument response;
  response["type"] = "result";
  response["request_id"] = requestId;
  const char* error = "Unknown tool";
  JsonObjectConst arguments = message["arguments"].as<JsonObjectConst>();
  if (arguments.isNull() || toolName == nullptr) {
    error = "Invalid invocation";
  } else {
    for (const Tool& tool : tools) {
      if (strcmp(toolName, tool.name) == 0) {
        error = tool.run(arguments, response["data"].to<JsonObject>());
        break;
      }
    }
  }
  response["ok"] = error == nullptr;
  if (error != nullptr) {
    response.remove("data");
    response["error"] = error;
  }
  if (!sendMessage(response)) {
    socketClient.disconnect();
  }
}

static void handleMessage(const uint8_t* payload, size_t length) {
  JsonDocument message;
  if (length > MAX_MESSAGE_BYTES || deserializeJson(message, payload, length)) {
    Serial.println("Pesan WebSocket tidak valid.");
    return;
  }
  const char* type = message["type"] | "";
  if (strcmp(type, "registered") == 0) {
    registered = true;
    awaitingRegistration = false;
    Serial.println("Tool terdaftar di bridge.");
  } else if (strcmp(type, "error") == 0) {
    awaitingRegistration = false;
    Serial.println(message["message"] | "Bridge menolak pesan.");
  } else if (registered && strcmp(type, "invoke") == 0) {
    handleInvocation(message);
  }
}

static void socketEvent(WStype_t type, uint8_t* payload, size_t length) {
  switch (type) {
    case WStype_CONNECTED:
      socketConnected = true;
      registered = false;
      if (!sendManifest()) {
        socketClient.disconnect();
      }
      break;
    case WStype_DISCONNECTED:
      socketConnected = false;
      registered = false;
      awaitingRegistration = false;
      break;
    case WStype_TEXT:
      handleMessage(payload, length);
      break;
    default:
      break;
  }
}

void setup() {
  Serial.begin(115200);
  pinMode(LED_PIN, OUTPUT);
  digitalWrite(LED_PIN, LED_ACTIVE_HIGH ? LOW : HIGH);
  WiFi.mode(WIFI_STA);
  WiFi.setAutoReconnect(true);
  WiFi.begin(WIFI_SSID, WIFI_PASSWORD);
  lastWifiAttempt = millis();
}

void loop() {
  if (WiFi.status() != WL_CONNECTED) {
    if (socketConnected) {
      socketClient.disconnect();
    }
    if (millis() - lastWifiAttempt >= WIFI_RETRY_MS) {
      lastWifiAttempt = millis();
      WiFi.reconnect();
    }
    delay(20);
    return;
  }

  if (!clockStarted) {
    configTime(0, 0, "pool.ntp.org", "time.nist.gov");
    clockStarted = true;
  }
  if (!socketStarted) {
    if (time(nullptr) < MIN_VALID_TIME) {
      delay(100);
      return;
    }
    if (HOMELAB_ROOT_CA[0] == '\0') {
      Serial.println("Isi HOMELAB_ROOT_CA di secrets.h.");
      delay(5000);
      return;
    }
    socketClient.beginSslWithCA(HOMELAB_HOST, 443, WS_PATH, HOMELAB_ROOT_CA, "");
    socketClient.setExtraHeaders(WS_HEADERS);
    socketClient.setReconnectInterval(3000);
    socketClient.onEvent(socketEvent);
    socketStarted = true;
  }

  socketClient.loop();
  if (awaitingRegistration && millis() - registrationStarted >= REGISTER_TIMEOUT_MS) {
    socketClient.disconnect();
  }
  delay(5);
}
