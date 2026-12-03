package org.json;

public class JSONArray {
    public int length() { return 0; }
    public String optString(int index, String fallback) { return fallback; }
    public JSONObject optJSONObject(int index) { return null; }
}
