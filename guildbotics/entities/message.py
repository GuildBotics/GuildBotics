from typing import ClassVar

from pydantic import BaseModel, Field


class Message(BaseModel):
    """
    A class representing a message in a chat channel.
    Attributes:
        content (str): The content of the message.
        author (str): The author of the message.
        author_type (str): The type of the author.
    """

    USER: ClassVar[str] = "User"

    content: str = Field("", description="The content of the message.")
    author: str = Field("", description="The author of the message.")
    author_type: str = Field(USER, description="The type of the author.")
