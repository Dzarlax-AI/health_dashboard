import { fireEvent, render, screen, within } from "@testing-library/react";
import * as api from "../../api/client";
import { ScoreScreen, ScoreRoute, type ScoreScreenData } from "./ScoreScreen";
import { supportsScore } from "./scoreData";

const base: ScoreScreenData = {
  catalog: 8, enabled: true, key: "energy", lang: "en", title: "Energy", date: "2031-03-11",
  hero: {id:"energy.hero", type:"ring", as_of:"2031-03-11", ring:{value_text:"50",fraction:0.5,caption:"of 100"}},
  blocks: [],
  explanation: {
    key:"energy",date:"2031-03-11",lang:"en",rule_version:"v3",status:"ok",title:"Energy reserve",
    value:{text:"50"},
    blocks:[{id:"energy.balance",type:"contributions",items:[{label:"Total",value:-20,text:"−20"}]}],
  },
};

afterEach(() => {vi.restoreAllMocks();});

it("keeps the current score when inspecting a different day and breaks long gaps", () => {
  const {container}=render(<ScoreScreen locale="en" data={{...base,timeline:[
    { label:"Current",date:"2031-03-11",points:[{time:"06:30",value:80},{time:"10:00",value:50}] },
    { label:"Previous",date:"2031-03-10",points:[{time:"11:10",value:0}] },
  ]}}/>);
  expect(container.querySelectorAll("polyline")).toHaveLength(2);
  fireEvent.click(screen.getByRole("button",{name:"06:30 · 80"}));
  expect(screen.getByText("06:30",{selector:"span"})).toBeVisible();
  fireEvent.click(screen.getByRole("button",{name:"Previous"}));
  expect(screen.getByRole("button",{name:"11:10 · 0"})).toHaveAttribute("aria-pressed","true");
  expect(screen.getByText("50", {selector:".sc-ring strong"})).toBeVisible();
  expect(screen.getByText("−20")).toBeVisible();
});

it("prefers drain rows and distinguishes a missing input from a measured zero", async () => {
  const get = vi.spyOn(api,"getScreen").mockResolvedValue({...base, explanation:{
    ...base.explanation, blocks:[...(base.explanation.blocks ?? []),{id:"energy.drain",type:"contributions",items:[
      {label:"Activity",value:0,text:"Zero"},{label:"Sustained load",text:"Waiting"},
    ]}],
  }});
  const {container}=render(<ScoreRoute domain="energy" locale="en">
    {score => score ? <ScoreScreen locale="en" data={score}/> : "Fallback"}
  </ScoreRoute>);
  expect(await screen.findByText("Waiting")).toBeVisible();
  expect(get).toHaveBeenCalledWith({path:{key:"energy"},query:{lang:"en",days:14,catalog:9}},expect.any(AbortSignal));
  expect(container.querySelectorAll(".explanation__bar")).toHaveLength(1);
  expect(screen.queryByText("Total")).toBeNull();
});

it("shows the server explanation when activity is still missing", () => {
  render(<ScoreScreen locale="en" data={{...base,explanation:{...base.explanation,blocks:[
    {id:"energy.drain",type:"text",text:"No activity data yet."},
  ]}}}/>);
  expect(screen.getByText("No activity data yet.")).toBeVisible();
});

it("switches to previous day, reuses the embedded explanation and follows linked rows", async () => {
  const load = vi.spyOn(api,"getExplanation").mockResolvedValue({...base.explanation,title:"Heart signal",key:"hrv"});
  const explanation = {...base.explanation, key:"readiness", title:"Recovery score", blocks:[
    {id:"readiness.previous",type:"text",tab_label:"Yesterday",text:"No change."},
    {id:"readiness.baseline",type:"changes",tab_label:"Usual",subtitle:"Compared with usual",
      items:[{label:"Sleep",value:1.5,text:"+1.5"}]},
    {type:"facts",items:[{label:"HRV",text:"34 ms",explanation_key:"hrv"}]},
  ]};
  render(<ScoreScreen locale="en" data={{...base,key:"section",params:{section:"recovery"},explanation}}/>);
  expect(screen.getByText("+1.5")).toBeVisible();
  fireEvent.click(screen.getByRole("button",{name:"Yesterday"}));
  expect(screen.getByText("No change.")).toBeVisible();
  expect(screen.queryByText("+1.5")).toBeNull();
  fireEvent.click(document.querySelector(".explanation__toggle--compact")!);
  const modal=within(await screen.findByRole("dialog"));
  expect(await modal.findByText("+1.5")).toBeVisible();
  expect(load).not.toHaveBeenCalled();
  fireEvent.click(modal.getByRole("button",{name:"HRV"}));
  expect(await modal.findByText("Heart signal")).toBeVisible();
  expect(load).toHaveBeenCalledWith("hrv","en",expect.any(AbortSignal),"2031-03-11");
});

it("rejects a stale or incompatible explanation and leaves the fallback route available", async () => {
  expect(supportsScore(base,"energy","en")).toBe(true);
  for(const fields of [{key:"readiness"},{date:"2031-03-09"},{value:{text:"51"}},{blocks:[]}]){
    expect(supportsScore({...base,explanation:{...base.explanation,...fields}},"energy","en")).toBe(false);
  }
  const get=vi.spyOn(api,"getScreen").mockResolvedValue({...base,catalog:7});
  render(<ScoreRoute domain="recovery" locale="en">{score=> score ? "New" : "Original"}</ScoreRoute>);
  expect(await screen.findByText("Original")).toBeVisible();
  expect(get).toHaveBeenCalledWith({path:{key:"section"},query:{catalog:8,section:"recovery",days:30,lang:"en"}},expect.any(AbortSignal));
});
