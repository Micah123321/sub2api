"""Read-only accounts/check transport adapted from turb-gpt-free-register.
Secrets arrive through stdin; never print request headers, proxies or error bodies.
"""
import json
import sys
import time
import uuid

PATH = "/backend-api/accounts/check/v4-2023-04-27"


def check(payload):
    try:
        from curl_cffi import requests
    except ImportError:
        return {"error": "TRANSPORT_UNAVAILABLE"}
    headers = {
        "Accept": "*/*",
        "Accept-Language": "en-US,en;q=0.9",
        "Referer": "https://chatgpt.com/",
        "Origin": "https://chatgpt.com",
        "oai-device-id": str(uuid.uuid4()),
        "oai-session-id": str(uuid.uuid4()),
        "oai-language": "en-US",
        "x-openai-target-path": PATH,
        "x-openai-target-route": PATH,
    }
    if payload.get("account_id"):
        headers["chatgpt-account-id"] = payload["account_id"]
    with requests.Session(impersonate="chrome", proxy=payload.get("proxy") or None, trust_env=False) as session:
        try:
            session.get("https://chatgpt.com/", timeout=5, allow_redirects=False)
        except Exception:
            pass
        headers["Authorization"] = "Bearer " + payload["token"]
        for attempt in range(2):
            try:
                response = session.get("https://chatgpt.com" + PATH + "?timezone_offset_min=-480",
                                       headers=headers, timeout=15, allow_redirects=False)
                status = response.status_code
                if status == 200:
                    try:
                        return {"http_status": status, "data": response.json()}
                    except Exception:
                        return {"error": "INVALID_RESPONSE"}
                if attempt == 0 and (status in (403, 408, 409, 425, 429) or status >= 500):
                    time.sleep(1.5)
                    continue
                return {"http_status": status}
            except Exception:
                if attempt == 0:
                    time.sleep(1.5)
                    continue
                return {"error": "NETWORK_ERROR"}
    return {"error": "NETWORK_ERROR"}


if __name__ == "__main__":
    try:
        result = check(json.load(sys.stdin))
    except Exception:
        result = {"error": "TRANSPORT_ERROR"}
    print(json.dumps(result, ensure_ascii=True))
