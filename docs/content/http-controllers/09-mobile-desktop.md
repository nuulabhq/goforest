# Call Forest from mobile and desktop apps

Display the starter API’s greeting in a native screen, a hybrid app or a desktop client. Each example makes the same HTTP request and checks the response before showing it.

## Choose the API address

[Start the API](/docs/http-controllers/frontends#start-the-api), then request `GET /api/greetings/Cedar`. The starter returns HTTP 200 with a single field.

```json
{"message":"Timber, Cedar! Welcome to Forest."}
```

Replace `https://api.example.com` in the examples with your service’s origin. Keep the `/api/greetings/Cedar` path. Test the full address in a browser on the device first.

| Where the app runs | How to reach the development machine |
| --- | --- |
| Desktop or iOS Simulator on the same Mac | Try `http://localhost:8080` for a local development build that permits HTTP. |
| [Android Emulator](https://developer.android.com/studio/run/emulator-networking-address) | `http://10.0.2.2:8080` reaches the host’s loopback interface. |
| Physical phone or tablet | Use a reachable HTTPS host. On a phone, `localhost` refers to the phone itself. |
| Production | Use your API’s HTTPS domain with a certificate the device trusts. |

If the app blocks a cleartext request, use an HTTPS development endpoint. Browser builds also need the API to allow the exact web origin through CORS. For Android, include the [internet permission](https://developer.android.com/develop/connectivity/network-ops/connecting) directly inside `<manifest>` in the app’s main `AndroidManifest.xml`.

```xml
<uses-permission android:name="android.permission.INTERNET" />
```

## React Native and Expo

Use this as `App.tsx` in a React Native app or as a screen in [Expo Router](https://docs.expo.dev/router/introduction/). Tap **Greet Cedar** to call the [built-in Fetch API](https://reactnative.dev/docs/network). The same button retries a failed request.

```tsx
import { useState } from 'react'
import { Button, Text, View } from 'react-native'

export default function GreetingScreen() {
  const [message, setMessage] = useState('')
  const [busy, setBusy] = useState(false)

  async function greet() {
    setBusy(true)
    try {
      const response = await fetch('https://api.example.com/api/greetings/Cedar')
      if (!response.ok) throw new Error(`HTTP ${response.status}`)
      const body = await response.json()
      if (typeof body?.message !== 'string') throw new Error('Invalid greeting')
      setMessage(body.message)
    } catch {
      setMessage('Could not load the greeting. Try again.')
    } finally {
      setBusy(false)
    }
  }

  return (
    <View style={{ padding: 48 }}>
      <Button title="Greet Cedar" disabled={busy} onPress={greet} />
      <Text>{busy ? 'Loading…' : message}</Text>
    </View>
  )
}
```

## Flutter

Run `flutter pub add http` in your Flutter project. Place `Greeting()` in a `Scaffold` body. Keep the [request future](https://docs.flutter.dev/cookbook/networking/fetch-data) in the state object so rebuilding the widget reuses the same request.

```dart
import 'dart:convert';
import 'package:flutter/material.dart';
import 'package:http/http.dart' as http;

Future<String> greet() async {
  final url = Uri.parse('https://api.example.com/api/greetings/Cedar');
  final response = await http.get(url).timeout(const Duration(seconds: 10));
  if (response.statusCode != 200) throw Exception('HTTP ${response.statusCode}');
  final body = jsonDecode(utf8.decode(response.bodyBytes));
  if (body is Map && body['message'] is String) return body['message'] as String;
  throw const FormatException('Invalid greeting');
}

class Greeting extends StatefulWidget {
  const Greeting({super.key});

  @override
  State<Greeting> createState() => _GreetingState();
}

class _GreetingState extends State<Greeting> {
  final request = greet();

  @override
  Widget build(BuildContext context) => FutureBuilder<String>(
    future: request,
    builder: (context, result) {
      if (result.hasError) return const Text('Could not load the greeting.');
      return Text(result.data ?? 'Loading…');
    },
  );
}
```

## Ionic and Capacitor

Place this component inside `IonContent` in an Ionic React page. [CapacitorHttp](https://capacitorjs.com/docs/apis/http) ships with `@capacitor/core`. Calling it directly lets the native app use the device’s HTTP client without changing how other code calls `fetch`.

```tsx
import { useState } from 'react'
import { IonButton } from '@ionic/react'
import { CapacitorHttp } from '@capacitor/core'

export function Greeting() {
  const [message, setMessage] = useState('')

  async function greet() {
    try {
      const { status, data } = await CapacitorHttp.get({
        url: 'https://api.example.com/api/greetings/Cedar',
        responseType: 'json',
      })
      if (status !== 200 || typeof data?.message !== 'string') {
        throw new Error('Unexpected response')
      }
      setMessage(data.message)
    } catch {
      setMessage('Could not load the greeting.')
    }
  }

  return <><IonButton onClick={greet}>Greet Cedar</IonButton><p>{message}</p></>
}
```

## SwiftUI

Show `GreetingView()` in an iOS 15 or newer app. [URLSession](https://developer.apple.com/documentation/foundation/urlsession/data(from:delegate:)) returns the response metadata alongside the body. Check the status before decoding the JSON as a greeting.

```swift
import Foundation
import SwiftUI

private struct Greeting: Decodable {
    let message: String
}

struct GreetingView: View {
    @State private var message = "Loading…"

    var body: some View {
        Text(message).task {
            do {
                guard let url = URL(string: "https://api.example.com/api/greetings/Cedar")
                else { throw URLError(.badURL) }
                let (data, response) = try await URLSession.shared.data(from: url)
                guard (response as? HTTPURLResponse)?.statusCode == 200
                else { throw URLError(.badServerResponse) }
                message = try JSONDecoder().decode(Greeting.self, from: data).message
            } catch {
                if !Task.isCancelled { message = "Could not load the greeting." }
            }
        }
    }
}
```

## Kotlin

In an Android Jetpack Compose app with Material 3 and Kotlin coroutines, call `Greeting()` from a screen. [Dispatchers.IO](https://developer.android.com/kotlin/coroutines/coroutines-adv) keeps the blocking connection off the UI thread. Compose owns the loading state while the screen is visible.

```kotlin
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.produceState
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONException
import org.json.JSONObject
import java.io.IOException
import java.net.HttpURLConnection
import java.net.URL

@Composable
fun Greeting() {
    val message = produceState(initialValue = "Loading…") {
        value = try {
            withContext(Dispatchers.IO) {
                val url = URL("https://api.example.com/api/greetings/Cedar")
                val connection = url.openConnection() as HttpURLConnection
                try {
                    connection.connectTimeout = 5000
                    connection.readTimeout = 10000
                    if (connection.responseCode != 200) throw IOException("Unexpected status")
                    val body = connection.inputStream.bufferedReader().use { it.readText() }
                    JSONObject(body).opt("message") as? String
                        ?: throw JSONException("Missing greeting")
                } finally {
                    connection.disconnect()
                }
            }
        } catch (e: IOException) {
            "Could not load the greeting."
        } catch (e: JSONException) {
            "Invalid greeting."
        }
    }
    Text(message.value)
}
```

## Electron

Add this to the CommonJS main process of an Electron app. [Electron’s networking API](https://www.electronjs.org/docs/latest/api/net) becomes available once the app is ready. This example opens a [native dialog](https://www.electronjs.org/docs/latest/api/dialog) so the renderer needs no additional privileges.

```javascript
const { app, dialog, net } = require('electron')

app.whenReady().then(async () => {
  try {
    const response = await net.fetch('https://api.example.com/api/greetings/Cedar')
    if (!response.ok) throw new Error(`HTTP ${response.status}`)
    const body = await response.json()
    if (typeof body?.message !== 'string') throw new Error('Invalid greeting')
    await dialog.showMessageBox({ message: body.message })
  } catch {
    dialog.showErrorBox('Forest', 'Could not load the greeting.')
  }
})
```

## Blazor

For a standalone [Blazor WebAssembly app](https://learn.microsoft.com/en-us/aspnet/core/blazor/call-web-api), use the `HttpClient` registered in `Program.cs`. Add `Pages/Forest.razor` and open `/forest`. The browser sends this request, so allow the web app’s origin in your Forest CORS settings.

```razor
@page "/forest"
@using System.Net.Http.Json
@using System.Text.Json
@inject HttpClient Http

<p>@message</p>

@code {
    private string message = "Loading…";
    private sealed record Greeting(string? Message);

    protected override async Task OnInitializedAsync()
    {
        try
        {
            var greeting = await Http.GetFromJsonAsync<Greeting>(
                "https://api.example.com/api/greetings/Cedar");
            message = greeting?.Message ?? "Missing greeting.";
        }
        catch (HttpRequestException) { message = "Could not load the greeting."; }
        catch (TaskCanceledException) { message = "Request canceled or timed out."; }
        catch (JsonException) { message = "Invalid greeting."; }
    }
}
```

To check the failure path, replace `Cedar` with `C`. The generated request type requires a name of at least two characters. Each client should show an error instead of displaying a success message.
