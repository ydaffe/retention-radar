--!strict
-- Tells the server what kind of device the player is on.
local GuiService = game:GetService("GuiService")
local ReplicatedStorage = game:GetService("ReplicatedStorage")
local UserInputService = game:GetService("UserInputService")

local platform = "desktop"
if UserInputService.VREnabled then
	platform = "vr"
elseif GuiService:IsTenFootInterface() then
	platform = "console"
elseif UserInputService.TouchEnabled and not UserInputService.MouseEnabled then
	platform = "mobile"
end

local event = ReplicatedStorage:WaitForChild("RadarPlatform") :: RemoteEvent
event:FireServer(platform)
