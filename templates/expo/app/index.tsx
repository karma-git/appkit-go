import { ScrollView, useColorScheme } from "react-native";
import { SafeAreaView } from "react-native-safe-area-context";
import { useState } from "react";
import {
  Theme,
  dark,
  light,
  Card,
  Field,
  Button,
  Feedback,
  Options,
  Progress,
} from "../ui";
export default function Home() {
  const p = useColorScheme() === "dark" ? dark : light,
    [name, set] = useState(""),
    [choice, pick] = useState(0),
    [saved, save] = useState("");
  return (
    <Theme.Provider value={p}>
      <SafeAreaView style={{ flex: 1, backgroundColor: p.paper }}>
        <ScrollView
          contentContainerStyle={{
            padding: 24,
            width: "100%",
            maxWidth: 540,
            alignSelf: "center",
          }}
        >
          <Card>
            <Feedback message="Choose a workspace layout" />
            <Progress
              label="Workspace preview"
              value={saved ? 1 : 0}
              total={1}
            />
            <Field
              accessibilityLabel="Workspace name"
              placeholder="Workspace name"
              placeholderTextColor={p.ink}
              value={name}
              onChangeText={(v) => {
                set(v);
                save("");
              }}
            />
            <Options
              label="Layout"
              items={["List", "Grid"]}
              value={choice}
              choose={(i) => {
                pick(i);
                save("");
              }}
            />
            <Button
              label="Preview"
              disabled={!name.trim()}
              run={() => save(name + " · " + (choice ? "Grid" : "List"))}
            />
            {saved && <Feedback ok message={saved} />}
          </Card>
        </ScrollView>
      </SafeAreaView>
    </Theme.Provider>
  );
}
