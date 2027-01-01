import { useEffect, useState } from "react";
import {
  View,
  Text,
  ScrollView,
  useWindowDimensions,
  useColorScheme,
  Platform,
} from "react-native";
import { SafeAreaView } from "react-native-safe-area-context";
import { StatusBar } from "expo-status-bar";
import createClient from "openapi-fetch";
import type { paths } from "../../api";
import { Theme, Button, Card, Feedback, Options, Progress } from "../../ui";
import { questions } from "../../lesson";
import { Coast } from "../../coast";
import { useHost, login, origin } from "../../host";

const api = createClient<paths>({ baseUrl: origin });
let session: Promise<string> | undefined;
async function authenticate() {
  const result = await api.POST("/api/session", { body: login });
  if (!result.data) throw Error();
  return result.data.token;
}
async function request(
  action: "read" | "reset" | "answer",
  step: number,
  choice: number,
  attempt: number,
) {
  const token = await (session ??= authenticate().catch((e) => {
    session = undefined;
    throw e;
  }));
  const headers = { Authorization: "Bearer " + token };
  const result =
    action === "read"
      ? await api.GET("/api/answers", { headers })
      : action === "reset"
        ? await api.DELETE("/api/answers", { headers, body: { attempt } })
        : await api.POST("/api/answers", {
            headers,
            body: { step, choice, attempt },
          });
  if (result.response.status === 401) session = undefined;
  if (!result.data) throw Error();
  return result.data;
}
import { day, night } from "../../palette";
export default function Lesson() {
  const host = useHost(),
    system = useColorScheme(),
    [override, toggle] = useState<boolean>();
  const dim = useWindowDimensions(),
    desktop = dim.width >= 800 && dim.fontScale < 1.4;
  const dimmed = override ?? (host.scheme ?? system) === "dark",
    p = dimmed ? night : day;
  const [choice, pick] = useState(-1),
    [step, advance] = useState(0),
    [attempt, setAttempt] = useState(1),
    [saved, set] = useState<number[]>([]),
    [hint, show] = useState(false),
    [status, change] = useState<"loading" | "failed" | "ready">("loading");
  function move(n: number) {
    advance(n);
    pick(-1);
    show(false);
  }
  async function sync(action: "read" | "answer" | "reset") {
    change("loading");
    try {
      const { scores, attempt: current } = await request(
        action,
        step,
        choice,
        attempt,
      );
      setAttempt(current);
      set(scores);
      if (action !== "answer" || scores.length !== step + 1)
        move(scores.length);
      change("ready");
    } catch {
      change("failed");
    }
  }
  useEffect(() => {
    void sync("read");
  }, []); // eslint-disable-line react-hooks/exhaustive-deps
  const q = questions[step],
    checked = step < saved.length,
    correct = !!saved[step];
  const title = {
    color: p.ink,
    fontSize: desktop ? 48 : 36,
    fontFamily: Platform.select({
      web: "Georgia, serif",
      ios: "Georgia",
      android: "serif",
    }),
  };
  return (
    <Theme.Provider value={p}>
      <SafeAreaView
        style={{ flex: 1, backgroundColor: p.paper, ...host.style }}
      >
        <StatusBar style={dimmed ? "light" : "dark"} />
        <ScrollView
          contentContainerStyle={{
            flexGrow: 1,
            justifyContent: "center",
            padding: desktop ? 32 : 14,
            maxWidth: 1020,
            width: "100%",
            alignSelf: "center",
            gap: 16,
          }}
        >
          <View className="flex-row items-center justify-between">
            <Text
              style={{
                color: p.accent,
                fontSize: 23,
                fontWeight: "800",
                flexShrink: 1,
              }}
            >
              ≋ Greek Drill
            </Text>
            <Button
              quiet
              label={dimmed ? "☀  День" : "☾  Ночь"}
              run={() => toggle(!dimmed)}
            />
          </View>
          <View style={{ flexDirection: desktop ? "row" : "column", gap: 16 }}>
            <View
              style={{
                borderRadius: 22,
                overflow: "hidden",
                width: desktop ? "42%" : "100%",
                height: desktop ? undefined : Math.min(dim.width * 0.42, 230),
              }}
            >
              <View style={{ position: "absolute", inset: 0 }}>
                <Coast dark={dimmed} desktop={desktop} />
              </View>
            </View>
            <View
              style={{
                flexGrow: 1,
                flexShrink: 1,
                flexBasis: desktop ? 0 : "auto",
              }}
            >
              <Card>
                <Progress
                  label="Прогресс урока"
                  value={saved.length}
                  total={questions.length}
                />
                {status === "loading" ? (
                  <Feedback message="Загрузка…" />
                ) : status === "failed" ? (
                  <>
                    <Feedback
                      ok={false}
                      message="Урок недоступен. Проверьте подключение и вход."
                    />
                    <Button label="Повторить" run={() => sync("read")} />
                  </>
                ) : !questions.length ? (
                  <Feedback message="Нет заданий" />
                ) : q ? (
                  <>
                    <View className="flex-row items-center justify-between flex-wrap">
                      <Text style={{ color: p.ink }}>
                        ПЕРЕВОД · {step + 1} / {questions.length}
                      </Text>
                      <Button quiet label="Подсказка" run={() => show(!hint)} />
                    </View>
                    <Text accessibilityRole="header" style={title}>
                      {q.word}
                    </Text>
                    {hint && <Feedback message={q.hint} />}
                    <Options
                      items={q.answers}
                      label="Выберите перевод"
                      value={choice}
                      choose={pick}
                      locked={checked}
                    />
                    {checked && (
                      <Feedback
                        ok={correct}
                        message={
                          (correct ? "✓ Верно! " : "✕ Неверно. ") + q.note
                        }
                      />
                    )}
                    <Button
                      disabled={choice < 0}
                      label={checked ? "Далее →" : "Проверить →"}
                      run={() => (checked ? move(step + 1) : sync("answer"))}
                    />
                  </>
                ) : (
                  <>
                    <Text style={title}>
                      {saved.reduce((a, b) => a + b, 0)} из {questions.length}
                    </Text>
                    {questions.map((item, i) => (
                      <Feedback
                        key={item.word}
                        ok={!!saved[i]}
                        message={(saved[i] ? "✓ " : "✕ ") + item.word}
                      />
                    ))}
                    <Button
                      label="Загрузить результат"
                      quiet
                      run={() => sync("read")}
                    />
                    <Button label="Начать заново" run={() => sync("reset")} />
                  </>
                )}
              </Card>
            </View>
          </View>
        </ScrollView>
      </SafeAreaView>
    </Theme.Provider>
  );
}
